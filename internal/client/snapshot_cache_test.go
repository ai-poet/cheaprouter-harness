package client

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type resumeTestTransport struct {
	mu          sync.Mutex
	node        protocol.NodeID
	topics      []protocol.Topic
	onSubscribe func(topic protocol.Topic) (link.Subscription, error)
}

func (t *resumeTestTransport) Target() protocol.NodeID { return t.node }
func (t *resumeTestTransport) WatchConnection(ctx context.Context, _ func(link.ConnectionInfo)) error {
	<-ctx.Done()
	return ctx.Err()
}
func (t *resumeTestTransport) Dispatch(context.Context, protocol.Request) (link.Admission, error) {
	return link.Admission{}, fault(protocol.ErrorCodeUnavailable, "unexpected dispatch")
}
func (t *resumeTestTransport) Open(context.Context, protocol.StreamID) (link.Stream, error) {
	return nil, fault(protocol.ErrorCodeUnavailable, "unexpected stream")
}
func (t *resumeTestTransport) Subscribe(_ context.Context, topic protocol.Topic) (link.Subscription, error) {
	t.mu.Lock()
	t.topics = append(t.topics, topic)
	fn := t.onSubscribe
	t.mu.Unlock()
	return fn(topic)
}

func TestSnapshotFileCacheRoundTrip(t *testing.T) {
	t.Parallel()
	node := protocol.NodeID{1}
	snap := projectionSnapshot(9)
	path := filepath.Join(t.TempDir(), "remote-cache", "node.json")

	if err := SaveSnapshotFile(path, snap); err != nil {
		t.Fatalf("SaveSnapshotFile: %v", err)
	}
	loaded, ok := LoadSnapshotFile(path, node)
	if !ok || loaded.Cursor != 9 || loaded.Node != node {
		t.Fatalf("LoadSnapshotFile = (%+v, %v), want cursor 9", loaded, ok)
	}
	if _, ok := LoadSnapshotFile(path, protocol.NodeID{2}); ok {
		t.Fatal("LoadSnapshotFile accepted mismatched NodeID")
	}
	if _, ok := LoadSnapshotFile("", node); ok {
		t.Fatal("LoadSnapshotFile accepted empty path")
	}
	if _, ok := LoadSnapshotFile(filepath.Join(t.TempDir(), "missing.json"), node); ok {
		t.Fatal("LoadSnapshotFile accepted missing file")
	}

	// Cursor 0 is ignored by SaveSnapshotFile and rejected on load.
	zeroPath := filepath.Join(t.TempDir(), "zero.json")
	if err := SaveSnapshotFile(zeroPath, projectionSnapshot(0)); err != nil {
		t.Fatalf("SaveSnapshotFile(cursor=0): %v", err)
	}
	if _, err := os.Stat(zeroPath); !os.IsNotExist(err) {
		t.Fatalf("SaveSnapshotFile(cursor=0) created file: %v", err)
	}

	// Corrupt JSON returns (zero, false).
	corruptPath := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{bad json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadSnapshotFile(corruptPath, node); ok {
		t.Fatal("LoadSnapshotFile accepted corrupt JSON")
	}
}

func TestSeedSnapshotAndNodeResumeBatch(t *testing.T) {
	t.Parallel()
	node := protocol.NodeID{1}
	user := protocol.User{ID: protocol.UserID{9}, State: "active"}
	cached := projectionSnapshot(5)
	cached.User = &user
	s1 := projectionSession(1, 1)
	s2 := projectionSession(2, 1)
	cached.Sessions = []protocol.Session{s1}
	cached.Worktrees = []protocol.Worktree{{ID: s1.Worktree}, {ID: s2.Worktree}}

	stream := &clientSubscription{updates: make(chan protocol.Update, 4), closed: make(chan struct{})}
	stream.updates <- protocol.Update{
		Kind: "events",
		Data: protocol.UpdateEventsPayload{
			Events: []protocol.EventEnvelope{
				{Node: node, Cursor: 6, Event: protocol.Event{Kind: "session_changed", Data: s2}},
			},
		},
	}

	transport := &resumeTestTransport{
		node: node,
		onSubscribe: func(topic protocol.Topic) (link.Subscription, error) {
			if topic.Kind != "node_resume" {
				t.Errorf("expected node_resume topic, got %q", topic.Kind)
			}
			resume, ok := topic.Data.(protocol.NodeResumeTopic)
			if !ok || resume.Cursor != 5 || resume.User == nil || *resume.User != user.ID {
				t.Errorf("unexpected resume payload: %#v", topic.Data)
			}
			return stream, nil
		},
	}

	controller := New(transport)
	defer controller.Close()
	if err := controller.SeedSnapshot(cached); err != nil {
		t.Fatalf("SeedSnapshot: %v", err)
	}
	if err := controller.Start(t.Context()); err != nil {
		t.Fatalf("Start with node_resume: %v", err)
	}
	got := controller.Snapshot()
	if got.Cursor != 6 || len(got.Sessions) != 2 {
		t.Fatalf("resumed snapshot cursor=%d sessions=%d, want cursor=6 sessions=2", got.Cursor, len(got.Sessions))
	}
}

func TestNodeResumeFallsBackToLegacyNodeTopic(t *testing.T) {
	t.Parallel()
	node := protocol.NodeID{1}
	cached := projectionSnapshot(5)
	fresh := projectionSnapshot(7)
	transport := &resumeTestTransport{
		node: node,
		onSubscribe: func(topic protocol.Topic) (link.Subscription, error) {
			if topic.Kind == "node_resume" {
				return nil, fault(protocol.ErrorCodePermissionDenied, "unknown topic on older node")
			}
			return testSubscription(fresh), nil
		},
	}
	controller := New(transport)
	defer controller.Close()
	if err := controller.SeedSnapshot(cached); err != nil {
		t.Fatalf("SeedSnapshot: %v", err)
	}
	if err := controller.Start(t.Context()); err != nil {
		t.Fatalf("Start fallback: %v", err)
	}
	if got := controller.Snapshot().Cursor; got != 7 {
		t.Fatalf("fallback snapshot cursor=%d, want 7", got)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.topics) != 2 || transport.topics[0].Kind != "node_resume" || transport.topics[1].Kind != "node" {
		t.Fatalf("topics = %#v, want [node_resume, node]", transport.topics)
	}
}

func TestConversationViewReusesEntriesAcrossStatsVersionAndAppends(t *testing.T) {
	t.Parallel()
	initial := conversationFixture()
	session := initial.Page.Session
	turn := initial.Page.Runs[0].Turn

	watch := &conversationWatch{
		session:    session,
		ctx:        t.Context(),
		projection: NewConversationProjection(initial.Node, session, 1),
	}
	c := &Client{conversations: map[protocol.SessionID]*conversationWatch{session: watch}}

	if applied, err := c.applyConversationUpdate(watch, 1, protocol.Update{Kind: "conversation_snapshot", Data: initial}); applied != Applied || err != nil {
		t.Fatalf("initial snapshot apply = (%v, %v)", applied, err)
	}
	first, ok := c.ConversationView(session, ConversationState{})
	if !ok || len(first.Snapshot.Page.Entries) != 1 {
		t.Fatalf("initial ConversationView = (%+v, %v)", first, ok)
	}

	// Statistics update advances statsVersion without mutating transcript or cloning Page.Entries.
	if applied, err := c.applyConversationUpdate(watch, 1, conversationFrame(*watch.projection.snapshot, "statistics", protocol.ConversationStatistics{Turns: 3})); applied != Applied || err != nil {
		t.Fatalf("statistics apply = (%v, %v)", applied, err)
	}
	rev1, statsVer1, hasStats := c.ConversationStatisticsVersion(session)
	if !hasStats || rev1 != initial.Page.Revision || statsVer1 == 0 {
		t.Fatalf("ConversationStatisticsVersion = (%d, %d, %v)", rev1, statsVer1, hasStats)
	}
	afterStats, ok := c.ConversationView(session, first)
	if !ok {
		t.Fatal("ConversationView missing after statistics")
	}
	if afterStats.SameViewSnapshot(first) {
		t.Fatal("SameViewSnapshot must be false after statistics frame")
	}
	if !afterStats.SameViewTranscript(first) {
		t.Fatal("SameViewTranscript should remain true across statistics-only frame")
	}
	if &afterStats.Snapshot.Page.Entries[0] != &first.Snapshot.Page.Entries[0] {
		t.Fatal("statistics-only update recloned Page.Entries")
	}
	if afterStats.Snapshot.Statistics == nil || afterStats.Snapshot.Statistics.Turns != 3 || first.Snapshot.Statistics != nil {
		t.Fatal("statistics view did not detach updated Statistics")
	}

	// Appending a canonical entry within the same entryEpoch reuses earlier immutable entries.
	entry2 := protocol.ConversationEntry{
		ID: "entry-2", Turn: turn, Sequence: 2, Author: "assistant",
		Parts: []protocol.ConversationPart{{Kind: "text", Data: "reply"}},
	}
	if applied, err := c.applyConversationUpdate(watch, 1, conversationFrame(*watch.projection.snapshot, "entry", entry2)); applied != Applied || err != nil {
		t.Fatalf("entry apply = (%v, %v)", applied, err)
	}
	afterAppend, ok := c.ConversationView(session, afterStats)
	if !ok || len(afterAppend.Snapshot.Page.Entries) != 2 {
		t.Fatalf("afterAppend entries = %d, ok=%v", len(afterAppend.Snapshot.Page.Entries), ok)
	}
	if afterAppend.SameViewTranscript(afterStats) {
		t.Fatal("SameViewTranscript must be false after new entry")
	}
	if &afterAppend.Snapshot.Page.Entries[0].Parts[0] != &afterStats.Snapshot.Page.Entries[0].Parts[0] {
		t.Fatal("appending an entry recloned prior immutable entry parts")
	}
	if !afterAppend.LiveEntry(2) || afterAppend.LiveEntry(1) {
		t.Fatalf("LiveEntry mismatch: seq1=%v seq2=%v", afterAppend.LiveEntry(1), afterAppend.LiveEntry(2))
	}

	// Hiding an entry resets entryEpoch so entries are freshly copied instead of reused.
	if applied, err := c.applyConversationUpdate(watch, 1, conversationFrame(*watch.projection.snapshot, "hidden", protocol.ConversationChangeHiddenPayload{ID: "entry-2", Turn: turn})); applied != Applied || err != nil {
		t.Fatalf("hidden apply = (%v, %v)", applied, err)
	}
	afterHide, ok := c.ConversationView(session, afterAppend)
	if !ok || len(afterHide.Snapshot.Page.Entries) != 1 {
		t.Fatalf("afterHide entries = %d, ok=%v", len(afterHide.Snapshot.Page.Entries), ok)
	}
	if &afterHide.Snapshot.Page.Entries[0].Parts[0] == &afterAppend.Snapshot.Page.Entries[0].Parts[0] {
		t.Fatal("hidden entry did not reset entryEpoch")
	}

	// Second statistics update advances statsVersion monotonically.
	if applied, err := c.applyConversationUpdate(watch, 1, conversationFrame(*watch.projection.snapshot, "statistics", protocol.ConversationStatistics{Turns: 4})); applied != Applied || err != nil {
		t.Fatalf("second statistics apply = (%v, %v)", applied, err)
	}
	_, statsVer2, hasStats2 := c.ConversationStatisticsVersion(session)
	if !hasStats2 || statsVer2 <= statsVer1 {
		t.Fatalf("statsVersion did not advance: %d -> %d", statsVer1, statsVer2)
	}
}
