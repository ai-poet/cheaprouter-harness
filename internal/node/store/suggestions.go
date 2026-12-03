package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const (
	maxPinnedStarters     = 12
	maxPinnedStarterBytes = 512
)

const SuggestionConfigurationCategory = "personal:suggestions"

func ReadSuggestionSettings(ctx context.Context, db *sql.Conn) (protocol.ConversationSuggestionSettings, error) {
	value, err := readPersonalSetting[protocol.ConversationSuggestionSettings](ctx, db, "suggestions")
	if value == nil {
		return protocol.DefaultConversationSuggestionSettings(), err
	}
	return *value, err
}

func saveSuggestionSettings(ctx context.Context, db *sql.Conn, input protocol.ConversationSuggestionSettings) (protocol.Output, []protocol.Event, error) {
	current, err := ReadSuggestionSettings(ctx, db)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	if err := checkRevision(current.Revision, input.Revision); err != nil {
		return protocol.Output{}, nil, err
	}
	var starters []string
	seen := make(map[string]bool)
	for _, prompt := range input.PinnedStarters {
		prompt = strings.TrimSpace(prompt)
		if prompt == "" || seen[prompt] {
			continue
		}
		if len(prompt) > maxPinnedStarterBytes || strings.ContainsAny(prompt, "\r\n") || !utf8.ValidString(prompt) {
			return protocol.Output{}, nil, invalid("invalid or oversized pinned starter prompt")
		}
		if len(starters) == maxPinnedStarters {
			return protocol.Output{}, nil, invalid("too many pinned starter prompts")
		}
		seen[prompt] = true
		starters = append(starters, prompt)
	}
	input.PinnedStarters = starters
	input.Revision, err = nextRevision(input.Revision)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	body, err := encode(input)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	if err := writePersonalSetting(ctx, db, "suggestions", body); err != nil {
		return protocol.Output{}, nil, err
	}
	event := protocol.Event{Kind: "suggestion_settings_changed", Data: protocol.EventSuggestionSettingsChangedPayload{Revision: input.Revision}}
	return protocol.Output{Kind: "suggestion_settings", Data: input}, []protocol.Event{event}, nil
}

// SuggestionTarget checks current access and membership; a replaced, rewound
// or superseded turn must not receive a late result. Joined input belongs to
// the completed turn and does not supersede it.
func SuggestionTarget(ctx context.Context, db *sql.Conn, run protocol.ConversationRun) (bool, error) {
	settings, err := ReadSuggestionSettings(ctx, db)
	if err != nil || !settings.Enabled {
		return false, err
	}
	if err := CheckPresentSessionAccess(ctx, db, run.Session); err != nil {
		return false, err
	}
	var eligible bool
	err = db.QueryRowContext(ctx, `SELECT s.state='active' AND
		EXISTS(SELECT 1 FROM conversation_turns h WHERE h.session=s.id AND h.turn=?2)
		AND NOT EXISTS(SELECT 1 FROM conversation_turns h JOIN agent_runs a ON a.turn=h.turn
			WHERE h.session=s.id AND json_extract(a.body,'$.sequence')>?3
			  AND coalesce(json_extract(a.body,'$.joined'),'')!=?2)
		FROM sessions s WHERE s.id=?1`, run.Session.String(), run.Turn.String(), run.Sequence).Scan(&eligible)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return eligible, err
}

func SaveTurnSuggestions(ctx context.Context, db *sql.Conn, run protocol.ConversationRun, suggestions []string) (bool, error) {
	eligible, err := SuggestionTarget(ctx, db, run)
	if err != nil || !eligible {
		return false, err
	}
	updated, err := ReadAgentRun(ctx, db, run.Turn)
	if err != nil || updated.Session != run.Session || updated.Revision != run.Revision ||
		updated.Kind != protocol.ConversationRunKindTask || updated.Status != protocol.ConversationStatusCompleted {
		return false, err
	}
	updated.Suggestions = suggestions
	err = putAgentRun(ctx, db, updated)
	return err == nil, err
}
