package live

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
	"lukechampine.com/blake3"
)

func TestHistoricalEmbedsUseEachProducingWorktree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, source, settle := readRecoveryFixture(t)
		session, old, current := protocol.SessionID{1}, protocol.WorktreeID{2}, protocol.WorktreeID{3}
		original, joined := protocol.TurnID{4}, protocol.TurnID{5}
		snapshot := r.snapshot()
		snapshot.Sessions = []protocol.Session{{ID: session, Worktree: current}}
		snapshot.Worktrees = []protocol.Worktree{{ID: old, Path: t.TempDir()}, {ID: current, Path: t.TempDir()}}
		r.snapshotCopy, r.snapshotRevision, r.snapshotRead = snapshot, r.controller.Revision(), true
		r.conversationSeen = map[protocol.SessionID]bool{session: true}
		state := client.ConversationState{Snapshot: protocol.DefaultConversationSnapshot(), Connected: true}
		state.Snapshot.Node = source.Target()
		page := &state.Snapshot.Page
		page.Session = session
		page.Runs = []protocol.ConversationRun{
			{Session: session, Turn: original, Worktree: old, Kind: "task", Status: "completed", Sequence: 1},
			{Session: session, Turn: joined, Worktree: current, Kind: "task", Status: "completed", Sequence: 2, Joined: &original},
		}
		const picture = "docs/compare.png"
		for _, run := range page.Runs {
			page.Entries = append(page.Entries, protocol.ConversationEntry{ID: run.Turn.String(), Sequence: run.Sequence, Turn: run.Turn, Author: "assistant",
				Parts: []protocol.ConversationPart{{Kind: "text", Data: "![compare](" + picture + ")"}}})
		}
		cv := &viewmodel.Conversation{ID: session.String(), Node: source.Target().String()}
		cv.Turns, cv.Session, _, _ = Conversation(state)
		if len(cv.Turns) != 1 {
			t.Fatalf("joined runs produced %d transcript rows", len(cv.Turns))
		}
		blocks := cv.Turns[0].Reply.Blocks
		if len(blocks) != 2 || blocks[0].SourceTurn != original.String() || blocks[1].SourceTurn != joined.String() {
			t.Fatalf("reply lost the producing turns: %+v", blocks)
		}
		r.bindTranscriptEmbeds(cv, *page, nil)

		var encoded bytes.Buffer
		if err := png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 20, 30))); err != nil {
			t.Fatal(err)
		}
		const report = "docs/report.md"
		var downloads []protocol.CommandDownloadFilePayload
		source.handle = func(req protocol.Request) (link.Response, bool) {
			if req.Command.Kind != "download_file" {
				return link.Response{}, false
			}
			input, _ := detail[protocol.CommandDownloadFilePayload](req.Command.Data)
			downloads = append(downloads, input)
			return link.Response{Output: protocol.Output{Kind: "file_download", Data: protocol.FileDownload{
				Stream: protocol.StreamID{1}, Worktree: input.Worktree, Path: input.Path, Size: uint64(len(source.image)),
				Revision: fmt.Sprintf("%x", blake3.Sum256(source.image)),
			}}}, true
		}

		source.image = encoded.Bytes()
		var imageIDs []string
		for _, block := range blocks {
			embed, ok := cv.Session.Embed(block.SourceTurn, picture)
			if !ok || embed.Image == nil {
				t.Fatalf("image missing for turn %s", block.SourceTurn)
			}
			imageIDs = append(imageIDs, embed.Image.ID)
			settle()
			img := r.resolveConversationImage(cv.ID, *embed.Image)
			if img.Width != 20 || img.Height != 30 {
				t.Fatalf("image from turn %s did not decode: %+v", block.SourceTurn, img)
			}
		}
		if imageIDs[0] == imageIDs[1] || len(downloads) != 2 || downloads[0].Worktree != old || downloads[1].Worktree != current {
			t.Fatalf("same path did not retain two sources: ids=%v downloads=%+v", imageIDs, downloads)
		}
		if _, ok := cv.Session.Embed((protocol.TurnID{9}).String(), picture); ok {
			t.Fatal("unknown source turn fell back to the current worktree")
		}

		source.image = []byte("original report")
		fallback, ok := cv.Session.Embed(original.String(), report)
		if !ok || fallback.File == nil || fallback.File.Editable {
			t.Fatalf("historical file fallback not read-only: %+v", fallback)
		}
		destination := filepath.Join(t.TempDir(), "report.md")
		r.attachments.native.SaveFile = func(name string, choose func(string)) {
			if name != "report.md" {
				t.Errorf("save name = %q", name)
			}
			choose(destination)
		}
		gate := make(chan struct{})
		source.openImage = func(ctx context.Context, _ protocol.StreamID) (link.Stream, error) {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &readRecoveryImageStream{Reader: bytes.NewReader(source.image)}, nil
		}
		r.downloadFileCard(&conversationActions{cv: cv}, *fallback.File, false)
		settle()
		if !r.attachments.saving || r.hasTransferDialog() {
			t.Error("the save should run in the background without a progress dialog")
		}
		close(gate)
		settle()
		if r.attachments.saving || r.hasTransferDialog() {
			t.Error("the save left an active transfer or completion dialog")
		}
		got, err := os.ReadFile(destination)
		if err != nil || !bytes.Equal(got, source.image) {
			t.Fatalf("historical download = %q, err=%v", got, err)
		}
		r.enqueue(func(c *ui.Context) {
			if !cv.Session.OpenTurnFile(c, original.String(), report+"#L3") ||
				!cv.Session.OpenTurnFile(c, original.String(), "../outside.md") ||
				cv.Session.OpenTurnFile(c, joined.String(), report) ||
				cv.Session.OpenTurnFile(c, original.String(), "#heading") {
				t.Error("file link did not respect source scope or normal routing")
			}
		})
		settle()
		if len(downloads) != 4 || !slices.EqualFunc(downloads[2:], []string{report, report}, func(request protocol.CommandDownloadFilePayload, want string) bool {
			return request.Worktree == old && request.Path == want
		}) {
			t.Fatalf("download and preview did not stay in the captured worktree: %+v", downloads)
		}

		// Closing the owning runtime while Save As is waiting for bytes must
		// discard the staging file without replacing the selected destination.
		gate = make(chan struct{})
		prior := []byte("keep this copy")
		if err := os.WriteFile(destination, prior, 0o600); err != nil {
			t.Fatal(err)
		}
		r.downloadFileCard(&conversationActions{cv: cv}, *fallback.File, false)
		settle()
		if !r.attachments.saving {
			t.Fatal("second save did not start")
		}
		r.closeAttachments()
		settle()
		got, err = os.ReadFile(destination)
		if err != nil || !bytes.Equal(got, prior) {
			t.Fatalf("cancelled save changed existing file: %q, %v", got, err)
		}
		if entries, err := os.ReadDir(filepath.Dir(destination)); err != nil || len(entries) != 1 {
			t.Fatalf("cancelled save left staging files: %v, %v", entries, err)
		}
	})
}
