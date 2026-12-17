package engine

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestDelegatedImageInput(t *testing.T) {
	t.Parallel()
	png := smallAttachmentPNG(t)
	image, note, other := protocol.NewAttachmentID(), protocol.NewAttachmentID(), protocol.NewAttachmentID()
	for _, test := range []struct {
		name, args      string
		image, rejected bool
	}{
		{"explicit", fmt.Sprintf(`{"task":"Inspect the scene","attachments":["%s"]}`, image), true, false},
		{"inline ID", fmt.Sprintf(`{"task":"Inspect the scene（%s）"}`, image), true, false},
		{"embedded ID", fmt.Sprintf(`{"task":"Inspect the scene itemX%sY"}`, image), false, false},
		{"unrelated", `{"task":"Inspect the scene description only"}`, false, false},
		{"opt out", fmt.Sprintf(`{"task":"Inspect the scene description (%s)","attachments":[]}`, image), false, false},
		{"unbound", fmt.Sprintf(`{"task":"Inspect the scene","attachments":["%s"]}`, other), false, true},
		{"duplicate", fmt.Sprintf(`{"task":"Inspect the scene","attachments":["%s","%s"]}`, image, image), false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := &scriptedModel{scripts: []script{
				response(call("delegate", "spawn_agent", test.args), finish()),
				response(text("Scene reviewed"), finish()),
				response(text("Report complete"), finish()),
			}}
			f := newFixture(t, m)
			if err := f.db.Node.Write(f.ctx, func(db *sql.Conn) error {
				for _, id := range []protocol.AttachmentID{image, note, other} {
					a := protocol.DefaultAttachment()
					a.ID = id
					a.Spec.Worktree = f.session.Worktree
					a.Spec.Name = "scene.png"
					a.Spec.MediaType = "image/png"
					a.Spec.Size = uint64(len(png))
					if id == note {
						a.Spec.Name = "note.txt"
						a.Spec.MediaType = "text/plain"
						a.Spec.Size = uint64(len("unrelated note"))
					}
					if err := store.InsertAttachment(f.ctx, db, f.node, a); err != nil {
						return err
					}
				}
				_, err := db.ExecContext(f.ctx, `UPDATE providers SET body=json_set(body,'$.provider.models[0].capabilities',json_object('vision',json('true')))`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			f.r.attachment = func(ctx context.Context, turn protocol.TurnID, id protocol.AttachmentID) (a protocol.Attachment, current bool, err error) {
				err = f.db.Node.Read(ctx, func(db *sql.Conn) error { var e error; a, e = store.ResolveTurnAttachment(ctx, db, turn, id); return e })
				return a, true, err
			}
			f.r.attachmentBytes = func(_ context.Context, a protocol.Attachment) ([]byte, error) {
				if a.ID == note {
					return []byte("unrelated note"), nil
				}
				return png, nil
			}
			input := protocol.DefaultConversationInput()
			input.Text = "Review attached inputs separately"
			input.Attachments = []protocol.AttachmentID{note, image}
			turn := f.command("submit_turn", &protocol.CommandSubmitTurnPayload{Session: f.session.ID, ExpectedRevision: f.session.Revision, Message: input}).Data.(protocol.QueuedTurn)
			f.start()
			f.waitRun(turn.ID, protocol.ConversationStatusCompleted)
			m.mu.Lock()
			defer m.mu.Unlock()
			if test.rejected {
				if len(m.calls) != 2 || !strings.Contains(promptText(m.calls[1]), input.Text) {
					t.Fatal("unauthorized attachment was delegated")
				}
				return
			}
			if len(m.calls) != len(m.scripts) {
				t.Fatalf("expected %d requests, got %d", len(m.scripts), len(m.calls))
			}
			child := m.calls[len(m.calls)-2]
			prompt := promptText(child)
			if !strings.Contains(prompt, "Inspect the scene") || strings.Contains(prompt, "unrelated note") || strings.Contains(prompt, input.Text) {
				t.Fatal("incorrect child task or leaked parent context")
			}
			var images int
			for _, message := range child.Prompt {
				for _, part := range message.Content {
					if file, ok := part.(fantasy.FilePart); ok && file.MediaType == "image/png" && bytes.Equal(file.Data, png) {
						images++
					}
				}
			}
			if (images == 1) != test.image || images > 1 {
				t.Fatalf("child received %d PNGs, want image: %t", images, test.image)
			}
		})
	}
}
