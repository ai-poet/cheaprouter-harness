package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestSubscriptionReadsOnlyTheDeliveredCursorWithCurrentAccess(t *testing.T) {
	node := nodeFixture(t)
	ctx := t.Context()
	caller := protocol.NodeID{37}
	write := func(f func(*sql.Conn) error) {
		t.Helper()
		if err := node.profile.Store.Node.Write(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	write(func(db *sql.Conn) error { return store.PairLinkPeer(ctx, db, caller, link.DirectionController) })
	stream, err := node.Subscribe(ctx, caller, protocol.Topic{Kind: "node"})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	initial, err := stream.Next(ctx)
	if err != nil || initial.Kind != "snapshot" {
		t.Fatalf("initial update = %+v, %v", initial, err)
	}
	project := protocol.NewProjectID()
	var recorded []protocol.EventEnvelope
	write(func(db *sql.Conn) error {
		if _, err := db.ExecContext(ctx, `INSERT INTO projects(id,name,path,appearance,visibility) VALUES(?1,'Delivery','/delivery','{}','shared')`, project.String()); err != nil {
			return err
		}
		event := protocol.Event{Kind: "plugin_values_changed", Data: protocol.EventPluginValuesChangedPayload{Name: "fixture", Project: &project}}
		var err error
		recorded, err = store.RecordEvents(ctx, db, node.ID(), []protocol.Event{event, event, event})
		if err != nil {
			return err
		}
		// An unreadable future audience must not poison the two valid deliveries before it.
		_, err = db.ExecContext(ctx, "UPDATE events SET audience=?1 WHERE cursor=?2", []byte("{"), recorded[2].Cursor)
		return err
	})
	node.publish()
	next := func(index int, kind string) {
		t.Helper()
		update, err := stream.Next(ctx)
		event, ok := update.Data.(protocol.EventEnvelope)
		if err != nil || update.Kind != "event" || !ok || event.Cursor != recorded[index].Cursor || event.Event.Kind != kind || kind == "cursor" && event.Event.Data != nil {
			t.Fatalf("delivery %d = %+v, %v; want %s", index, update, err, kind)
		}
	}
	next(0, "plugin_values_changed")
	write(func(db *sql.Conn) error {
		_, err := db.ExecContext(ctx, "UPDATE projects SET visibility='private' WHERE id=?1", project.String())
		return err
	})
	next(1, "cursor") // No publish hint: delivery must independently observe the commit.
	if update, err := stream.Next(ctx); err != nil || update.Kind != "reset_required" || update.Data != nil {
		t.Fatalf("malformed audience disclosed an event or did not reset: %+v, %v", update, err)
	}
	topic := protocol.Topic{Kind: "node"}
	verified, err := node.authorizeTopic(ctx, caller, topic)
	if err != nil {
		t.Fatal(err)
	}
	// Revoke after the precheck, while the source is producing an otherwise valid update.
	source := deliverySource(func(ctx context.Context) (protocol.Update, error) {
		err := node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error { return store.SetLinkTrust(ctx, db, caller, false) })
		return initial, err
	})
	guarded := node.trackSubscription(verified, caller, topic, source)
	defer guarded.Close()
	if update, err := guarded.Next(ctx); !pluginMessageFault(err, protocol.ErrorCodePermissionDenied) || update.Data != nil {
		t.Fatalf("revoked controller received an in-flight update: %+v, %v", update, err)
	}
}

type deliverySource func(context.Context) (protocol.Update, error)

func (source deliverySource) Next(ctx context.Context) (protocol.Update, error) { return source(ctx) }
func (source deliverySource) Close() error                                      { return nil }

func TestSubscriptionResumeReadsEveryPageInItsOwnCursorAndAccessScope(t *testing.T) {
	node := nodeFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	caller := protocol.NodeID{38}
	project := protocol.NewProjectID()
	event := protocol.Event{Kind: "plugin_values_changed", Data: protocol.EventPluginValuesChangedPayload{Name: "fixture", Project: &project}}
	var history []protocol.EventEnvelope
	write := func(f func(*sql.Conn) error) {
		t.Helper()
		if err := node.profile.Store.Node.Write(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	write(func(db *sql.Conn) error {
		if err := store.PairLinkPeer(ctx, db, caller, link.DirectionController); err != nil {
			return err
		}
		appearance, err := json.Marshal(protocol.DefaultProjectsAppearance())
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO projects(id,name,path,appearance,visibility) VALUES(?1,'Replay','/replay',?2,'shared')`, project.String(), appearance); err != nil {
			return err
		}
		// EventPage reads at most 128 rows. Both cursors span multiple pages.
		changes := make([]protocol.Event, 140)
		for i := range changes {
			changes[i] = event
		}
		history, err = store.RecordEvents(ctx, db, node.ID(), changes)
		return err
	})
	resume := func(caller protocol.NodeID, cursor uint64, user *protocol.UserID) link.Subscription {
		t.Helper()
		encoded, err := json.Marshal(protocol.Topic{Kind: "node_resume", Data: protocol.NodeResumeTopic{Cursor: cursor, User: user}})
		if err != nil {
			t.Fatal(err)
		}
		var topic protocol.Topic
		if err := json.Unmarshal(encoded, &topic); err != nil {
			t.Fatal(err)
		}
		stream, err := node.Subscribe(ctx, caller, topic)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stream.Close() })
		return stream
	}
	guest := resume(caller, history[0].Cursor, nil)
	owner := resume(node.ID(), history[7].Cursor, nil)
	// Access changes after subscription creation but before replay delivery.
	write(func(db *sql.Conn) error {
		_, err := db.ExecContext(ctx, "UPDATE projects SET visibility='private' WHERE id=?1", project.String())
		return err
	})
	next := func(stream link.Subscription) protocol.Update {
		t.Helper()
		update, err := stream.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return update
	}
	checkRange := func(update protocol.Update, from int, kind string) {
		t.Helper()
		body, err := json.Marshal(update)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &update); err != nil {
			t.Fatal(err)
		}
		batch, ok := update.Data.(*protocol.UpdateEventsPayload)
		if update.Kind != "events" || !ok || len(batch.Events) != len(history)-from {
			t.Fatalf("resume at index %d returned incomplete replay: %s, %v", from, update.Kind, batch)
		}
		for i, value := range batch.Events {
			if value.Node != node.ID() || value.Cursor != history[from+i].Cursor || value.Event.Kind != kind || kind == "cursor" && value.Event.Data != nil {
				t.Fatalf("resume from %d: event %d = %+v; want %s at %d", from, i, value, kind, history[from+i].Cursor)
			}
		}
	}
	checkRange(next(guest), 1, "cursor")
	checkRange(next(owner), 8, event.Kind)
	head := history[len(history)-1].Cursor
	checkRange(next(resume(node.ID(), head, nil)), len(history), event.Kind)
	snapshot, err := node.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := next(resume(caller, history[0].Cursor, &snapshot.User.ID)); got.Kind != "snapshot" {
		t.Fatalf("mismatched resume user received %q, want snapshot", got.Kind)
	}
	write(func(db *sql.Conn) error {
		_, err := store.RecordEvents(ctx, db, node.ID(), []protocol.Event{event})
		return err
	})
	node.publish()
	for _, stream := range []link.Subscription{owner, guest} {
		update := next(stream)
		envelope, ok := update.Data.(protocol.EventEnvelope)
		if update.Kind != "event" || !ok || envelope.Cursor != head+1 {
			t.Fatalf("first live delivery = %+v, want cursor %d", update, head+1)
		}
	}
	// An unreadable second page requires a snapshot, not partial resume.
	write(func(db *sql.Conn) error {
		_, err := db.ExecContext(ctx, "UPDATE events SET audience=?1 WHERE cursor=?2", []byte("{"), history[134].Cursor)
		return err
	})
	if got := next(resume(node.ID(), history[0].Cursor, nil)); got.Kind != "snapshot" {
		t.Fatalf("invalid second page returned %q, want snapshot", got.Kind)
	}
}
