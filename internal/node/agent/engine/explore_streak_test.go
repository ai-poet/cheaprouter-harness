package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestMainTurnExploreStreakNudgeAndReset(t *testing.T) {
	t.Parallel()
	t.Run("nudges editing turn at step 5 and resets after edit", func(t *testing.T) {
		read := objectTool("read_file", true, true, func(_ context.Context, _ canonical.ToolRequest) ToolResult {
			return ToolResult{Value: map[string]any{"ok": true}}
		})
		readOp := protocol.ToolOperationReadFile
		read.Binding = &store.ApprovalBinding{Operation: &readOp}
		edit := objectTool("edit_file", false, false, func(_ context.Context, _ canonical.ToolRequest) ToolResult {
			return ToolResult{Value: map[string]any{"edited": true}}
		})
		editOp := protocol.ToolOperationEditFile
		edit.Binding = &store.ApprovalBinding{Operation: &editOp}

		var scripts []script
		for i := range exploreEditWarnAt {
			scripts = append(scripts, response(call("r"+string(rune('a'+i)), "read_file", `{}`), finish()))
		}
		scripts = append(scripts,
			response(call("e1", "edit_file", `{}`), finish()),
			response(call("rafter", "read_file", `{}`), finish()),
			response(text("Done"), finish()),
		)
		model := &scriptedModel{scripts: scripts}
		fixture := newFixture(t, model, read, edit)
		fixture.start()
		fixture.waitRun(fixture.submit("Explore then edit"), protocol.ConversationStatusCompleted)

		for i := range exploreEditWarnAt {
			if strings.Contains(promptText(model.calls[i]), "Exploration check:") {
				t.Fatalf("unexpected exploration nudge on step %d", i+1)
			}
		}
		if got := promptText(model.calls[exploreEditWarnAt]); !strings.Contains(got, "If you already have enough evidence, start implementing on this step (or answer concisely if this is a read-only task) instead of broadening exploration.") {
			t.Fatalf("expected dual-mode exploration nudge after 5 read-only steps, prompt:\n%s", got)
		}
		// After edit_file on step 6, step 8 (after 1 more read_file) must not receive a second nudge.
		if strings.Count(promptText(model.calls[len(model.calls)-1]), "Exploration check:") != 1 {
			t.Fatalf("expected exploration streak to reset after edit_file, count=%d", strings.Count(promptText(model.calls[len(model.calls)-1]), "Exploration check:"))
		}
	})

	t.Run("nudges read-only turn at step 8 not step 5", func(t *testing.T) {
		read := objectTool("read_file", true, true, func(_ context.Context, _ canonical.ToolRequest) ToolResult {
			return ToolResult{Value: map[string]any{"ok": true}}
		})
		readOp := protocol.ToolOperationReadFile
		read.Binding = &store.ApprovalBinding{Operation: &readOp}

		var scripts []script
		for i := range exploreReadOnlyWarnAt {
			scripts = append(scripts, response(call("r"+string(rune('a'+i)), "read_file", `{}`), finish()))
		}
		scripts = append(scripts, response(text("Summary"), finish()))
		model := &scriptedModel{scripts: scripts}
		fixture := newFixture(t, model, read)
		fixture.start()
		fixture.waitRun(fixture.submit("Read-only audit"), protocol.ConversationStatusCompleted)

		if strings.Contains(promptText(model.calls[exploreEditWarnAt]), "Exploration check:") {
			t.Fatalf("read-only turn nudged too early at step %d", exploreEditWarnAt+1)
		}
		if got := promptText(model.calls[exploreReadOnlyWarnAt]); !strings.Contains(got, "Exploration check: you have spent 8 consecutive steps reading or searching (8 reads).") {
			t.Fatalf("expected read-only exploration nudge at step 9, prompt:\n%s", got)
		}
	})
}
