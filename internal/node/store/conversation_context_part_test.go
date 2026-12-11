package store

import (
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestCanonicalEntryHidesContextPartFromTranscriptAndAssets(t *testing.T) {
	t.Parallel()
	turn := protocol.NewTurnID()
	textPart := uint64(0)
	contextPart := uint64(1)
	source := canonical.InputUser
	record := canonical.NewRecord(
		turn,
		"message",
		canonical.NewMessage(
			canonical.User,
			canonical.Text(textPart, "Draft a short release note"),
			canonical.Text(contextPart, "Hidden workbench context: https://hidden.example/should-not-leak"),
		),
		time.Now(),
	)
	record.Provenance.Author = "user"
	record.Metadata.Input = &canonical.Input{
		Turn:        &turn,
		Source:      &source,
		TextPart:    &textPart,
		ContextPart: &contextPart,
	}

	entry, err := canonicalEntry(record, 1, nil)
	if err != nil {
		t.Fatalf("canonicalEntry failed: %v", err)
	}
	if len(entry.Parts) != 1 {
		t.Fatalf("expected only 1 visible part (user text), got %d: %+v", len(entry.Parts), entry.Parts)
	}
	if got, _ := entry.Parts[0].Data.(string); got != "Draft a short release note" {
		t.Fatalf("unexpected visible user text: %q", got)
	}

	items, _, err := conversationAssetItems(t.Context(), nil, record, protocol.NewWorktreeID(), nil)
	if err != nil {
		t.Fatalf("conversationAssetItems failed: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected hidden context part links excluded from assets, got %+v", items)
	}
}
