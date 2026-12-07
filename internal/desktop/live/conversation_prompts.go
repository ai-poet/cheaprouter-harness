package live

import (
	"slices"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func (r *Runtime) conversationPrompts(c *ui.Context, cv *viewmodel.Conversation, page protocol.ConversationPage, ctx *composer.Context) []string {
	if ctx.Readonly || ctx.Child || cv.Session.Loading || cv.Session.Connection != conversation.Connected ||
		cv.Running() || r.composerOutgoing[cv.ID] != nil || r.draftSubmitted(cv) {
		return nil
	}
	state := &r.localRuntime().promptSettings
	if len(cv.Turns) == 0 {
		prompts := slices.Clone(state.saved.PinnedStarters)
		if cv.Directory != nil {
			for _, key := range templateStarterKeys(r.snapshot(), cv.Directory) {
				prompt := i18n.T(c, key)
				if !slices.Contains(prompts, prompt) {
					prompts = append(prompts, prompt)
				}
			}
		}
		return prompts
	}
	if !state.known || !state.saved.Enabled || state.model.Pending && !state.model.Draft.Enabled {
		return nil
	}
	last := cv.Turns[len(cv.Turns)-1]
	if last.Reply.Status != conversation.Completed {
		return nil
	}
	return latestSuggestions(page.Runs, last.ID)
}

func latestSuggestions(runs []protocol.ConversationRun, displayedTurn string) []string {
	var latest *protocol.ConversationRun
	for i := range runs {
		run := &runs[i]
		if run.Joined == nil && (latest == nil || run.Sequence > latest.Sequence) {
			latest = run
		}
	}
	if latest == nil || latest.Turn.String() != displayedTurn || latest.Kind != protocol.ConversationRunKindTask ||
		latest.Status != protocol.ConversationStatusCompleted {
		return nil
	}
	return latest.Suggestions
}

func templateStarterKeys(snapshot protocol.Snapshot, contact *viewmodel.DirectoryContact) []string {
	switch contact.Kind {
	case protocol.DirectoryBot:
		for _, role := range snapshot.Roles {
			if role.ID.String() != contact.ID {
				continue
			}
			switch role.TemplateKey {
			case "assistant":
				return []string{"starter_template_assistant"}
			case "explore":
				return []string{"starter_template_explore"}
			case "research":
				return []string{"starter_template_research"}
			}
			return nil
		}
	case protocol.DirectoryTeam:
		for _, team := range snapshot.Teams {
			if team.ID.String() != contact.ID {
				continue
			}
			switch team.TemplateKey {
			case "research-squad":
				return []string{"starter_template_research_team"}
			case "delivery-squad":
				return []string{"starter_template_delivery_team"}
			case "bugfix-squad":
				return []string{"starter_template_bugfix_team"}
			}
			return nil
		}
	}
	return nil
}
