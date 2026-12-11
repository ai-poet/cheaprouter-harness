package engine

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/clock"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestInputRecordCapturesHiddenContextPart(t *testing.T) {
	t.Parallel()
	rt := &Runtime{clock: clock.System{}}
	turn := protocol.NewTurnID()

	withCtx := inputRecord(turn, protocol.ConversationInput{
		Text:    "Summarize this document",
		Context: "  Active workbench mode: writing  ",
	}, rt)
	msg := withCtx.Message()
	if msg == nil || len(msg.Content) != 2 {
		t.Fatalf("expected 2 text blocks (user + context), got %+v", msg)
	}
	if withCtx.Metadata.Input == nil || withCtx.Metadata.Input.TextPart == nil || *withCtx.Metadata.Input.TextPart != 0 {
		t.Fatalf("unexpected TextPart metadata: %+v", withCtx.Metadata.Input)
	}
	if withCtx.Metadata.Input.ContextPart == nil || *withCtx.Metadata.Input.ContextPart != 1 {
		t.Fatalf("expected ContextPart=1, got %+v", withCtx.Metadata.Input)
	}
	if got := msg.Content[1].Data.(*canonical.TextContent).Text; got != "Active workbench mode: writing" {
		t.Fatalf("context block text = %q, want trimmed context", got)
	}

	withoutCtx := inputRecord(turn, protocol.ConversationInput{
		Text:    "Plain message",
		Context: "   ",
	}, rt)
	if withoutCtx.Metadata.Input == nil || withoutCtx.Metadata.Input.ContextPart != nil {
		t.Fatalf("blank context must not set ContextPart: %+v", withoutCtx.Metadata.Input)
	}
	if len(withoutCtx.Message().Content) != 1 {
		t.Fatalf("blank context must not append a block: %+v", withoutCtx.Message().Content)
	}
}
