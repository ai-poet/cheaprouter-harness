package node

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type suggestionScript struct {
	fantasy.LanguageModel
	main       atomic.Int32
	suggestion atomic.Int32
	followUp   func(context.Context, fantasy.Call, int32) (fantasy.StreamResponse, error)
}

func (s *suggestionScript) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	if len(call.Prompt) > 0 {
		for _, part := range call.Prompt[0].Content {
			if text, ok := part.(fantasy.TextPart); ok && strings.HasPrefix(text.Text, "Suggest what the user") {
				return s.followUp(ctx, call, s.suggestion.Add(1))
			}
		}
	}
	s.main.Add(1)
	return suggestionStream("The fixture reply"), nil
}

func suggestionStream(text string) fantasy.StreamResponse {
	return func(yield func(fantasy.StreamPart) bool) {
		if yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "text", Delta: text}) {
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
		}
	}
}

func suggestionNode(t *testing.T, script *suggestionScript) (*Node, protocol.Session) {
	t.Helper()
	node, err := StartWithOptions(t.Context(), filepath.Join(t.TempDir(), "profile"), Options{
		MCP: fixtureMCPOptions(), scriptedSuggestions: true, Model: func(context.Context, model.Binding) (fantasy.LanguageModel, error) {
			return script, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := node.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	provider := protocol.DefaultConversationProvider()
	provider.ID, provider.Name, provider.Enabled = protocol.NewProviderID(), "Suggestion fixture", true
	provider.Api, provider.Authentication = protocol.ConversationModelApiChatCompletions, protocol.AuthenticationApiKey
	provider.Endpoint, provider.DefaultModel = "https://fixture.invalid/v1", "fixture"
	entry := protocol.DefaultConversationModel()
	entry.ID, entry.Context, entry.Output, entry.Tools = provider.DefaultModel, 32000, 8192, true
	provider.Models = []protocol.ConversationModel{entry}
	secret := protocol.NewSecret("fixture-secret")
	commandFixture(t, node, protocol.Command{Kind: "save_provider", Data: protocol.CommandSaveProviderPayload{Provider: provider, Secret: &secret}})
	config := protocol.DefaultSessionConfig()
	config.Provider, config.Model, config.Mode, config.Permission = provider.ID, entry.ID, protocol.WorkModeCode, protocol.PermissionProject
	session := commandFixture(t, node, protocol.Command{Kind: "create_session", Data: protocol.CommandCreateSessionPayload{Config: &config}}).Data.(protocol.Session)
	return node, session
}

func submitSuggestionTurn(t *testing.T, node *Node, session protocol.Session, text string) protocol.TurnID {
	t.Helper()
	input := protocol.DefaultConversationInput()
	input.Text = text
	return commandFixture(t, node, protocol.Command{Kind: "submit_turn", Data: protocol.CommandSubmitTurnPayload{
		Session: session.ID, ExpectedRevision: session.Revision, Message: input,
	}}).Data.(protocol.QueuedTurn).ID
}

func TestSuggestionsDefaultAndNonblocking(t *testing.T) {
	t.Parallel()
	const firstInput = "First fixture input"
	const secondInput = "Second fixture input"
	started, release, settled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	script := &suggestionScript{followUp: func(ctx context.Context, call fantasy.Call, index int32) (fantasy.StreamResponse, error) {
		if len(call.Tools) != 0 || len(call.Prompt) != 2 || call.MaxOutputTokens == nil || *call.MaxOutputTokens != 1024 {
			t.Error("expected one short system/user request with no tools")
			return nil, errors.New("invalid auxiliary call")
		}
		want := firstInput
		if index != 1 {
			want = secondInput
		}
		pair, ok := call.Prompt[1].Content[0].(fantasy.TextPart)
		if !ok || pair.Text != `{"user":"`+want+`","assistant":"The fixture reply"}` {
			t.Errorf("auxiliary call included unexpected context: %+v", call.Prompt[1])
		}
		switch index {
		case 1:
			context.AfterFunc(ctx, func() { close(settled) })
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return suggestionStream(`["Old follow-up", "Old second follow-up"]`), nil
		case 2:
			return suggestionStream(`["  Show an example? ", "Compare alternatives", "Compare alternatives", "List assumptions", "Check a constraint", "Omit the fifth"]`), nil
		default:
			t.Error("suggestions made an extra request")
			return nil, errors.New("unexpected request")
		}
	}}
	node, session := suggestionNode(t, script)
	ctx, cancel := context.WithTimeout(t.Context(), testBudget())
	defer cancel()
	controller := client.New(link.NewLocal(node.ID(), node.ID(), node))
	if err := controller.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	settings, err := controller.Do(ctx, protocol.Command{Kind: "read_suggestion_settings"})
	if err != nil {
		t.Fatal(err)
	}
	if value := settings.Data.(protocol.ConversationSuggestionSettings); !value.Enabled || value.Revision != 0 {
		t.Fatalf("unexpected default settings: %+v", value)
	}
	changed := make(chan struct{}, 1)
	unwatch, err := controller.WatchConversation(ctx, session.ID, func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unwatch()
	wait := func(signal <-chan struct{}) {
		t.Helper()
		select {
		case <-signal:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	first := submitSuggestionTurn(t, node, session, firstInput)
	wait(started)
	if run := waitDiagnosticTurn(t, ctx, node, first); run.Status != protocol.ConversationStatusCompleted || len(run.Suggestions) != 0 {
		t.Fatalf("main turn waited for suggestions or did not complete: %+v", run)
	}
	second := submitSuggestionTurn(t, node, session, secondInput)
	want := []string{"Show an example", "Compare alternatives", "List assumptions", "Check a constraint"}
	for {
		if state, ok := controller.Conversation(session.ID); ok {
			if state.Err != nil {
				t.Fatal(state.Err)
			}
			if slices.ContainsFunc(state.Snapshot.Page.Runs, func(run protocol.ConversationRun) bool {
				return run.Turn == second && run.Status == protocol.ConversationStatusCompleted && slices.Equal(run.Suggestions, want)
			}) {
				break
			}
		}
		wait(changed)
	}
	close(release)
	wait(settled)
	if run := waitDiagnosticTurn(t, ctx, node, first); len(run.Suggestions) != 0 {
		t.Fatalf("superseded turn was updated: %+v", run)
	}
	if run := waitDiagnosticTurn(t, ctx, node, second); !slices.Equal(run.Suggestions, want) {
		t.Fatalf("newest turn did not retain its own suggestions: %+v", run)
	}
	if script.main.Load() != 2 || script.suggestion.Load() != 2 {
		t.Fatalf("main calls=%d, suggestion calls=%d; want two of each", script.main.Load(), script.suggestion.Load())
	}
}

func TestSuggestionsDisabledOrFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		extraCalls int32
		response   string
	}{
		{name: "disabled"},
		{name: "transient failure", extraCalls: 1},
		{name: "too few unique suggestions", extraCalls: 1, response: `["Only one", "Only one?"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := make(chan (<-chan struct{}), 2)
			script := &suggestionScript{followUp: func(ctx context.Context, _ fantasy.Call, _ int32) (fantasy.StreamResponse, error) {
				select {
				case calls <- ctx.Done():
				default:
				}
				if tc.response != "" {
					return suggestionStream(tc.response), nil
				}
				return nil, &fantasy.ProviderError{StatusCode: 503, Message: "fixture gateway unavailable"}
			}}
			node, session := suggestionNode(t, script)
			ctx, cancel := context.WithTimeout(t.Context(), testBudget())
			defer cancel()
			if tc.extraCalls == 0 {
				initial := commandFixture(t, node, protocol.Command{Kind: "save_suggestion_settings", Data: protocol.ConversationSuggestionSettings{
					Enabled: true, PinnedStarters: []string{"  Give me a starting point ", " ", "Give me a starting point"},
				}}).Data.(protocol.ConversationSuggestionSettings)
				initial.Enabled = false
				saved := commandFixture(t, node, protocol.Command{Kind: "save_suggestion_settings", Data: initial}).Data.(protocol.ConversationSuggestionSettings)
				if saved.Enabled || saved.Revision != 2 || !slices.Equal(saved.PinnedStarters, []string{"Give me a starting point"}) {
					t.Fatalf("switch save lost pinned starters or revision: %+v", saved)
				}
				if snapshot := snapshotFixture(t, node); snapshot.SuggestionSettingsRevision != saved.Revision {
					t.Fatalf("snapshot settings revision = %d, want %d", snapshot.SuggestionSettingsRevision, saved.Revision)
				}
				stale := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{Kind: "save_suggestion_settings", Data: initial}))
				if stale.Fault == nil || stale.Fault.Code != protocol.ErrorCodeRevisionConflict {
					t.Fatalf("stale save was not rejected: %+v", stale)
				}
			}
			turn := submitSuggestionTurn(t, node, session, "Fixture input")
			if run := waitDiagnosticTurn(t, ctx, node, turn); run.Status != protocol.ConversationStatusCompleted || run.Error != nil {
				t.Fatalf("auxiliary operation affected the main turn: %+v", run)
			}
			if tc.extraCalls != 0 {
				select {
				case settled := <-calls:
					select {
					case <-settled:
					case <-ctx.Done():
						t.Fatal("failed suggestions did not settle")
					}
				case <-ctx.Done():
					t.Fatal("enabled suggestions did not send a request")
				}
			} else {
				select {
				case <-calls:
					t.Fatal("disabled suggestions sent a request")
				case <-time.After(250 * time.Millisecond):
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if run := waitDiagnosticTurn(t, ctx, node, turn); run.Error != nil || len(run.Suggestions) != 0 {
				t.Fatalf("failed or disabled suggestion was not silent: %+v", run)
			}
			if script.main.Load() != 1 || script.suggestion.Load() != tc.extraCalls {
				t.Fatalf("main calls=%d, suggestion calls=%d; want 1 and %d", script.main.Load(), script.suggestion.Load(), tc.extraCalls)
			}
		})
	}
}
