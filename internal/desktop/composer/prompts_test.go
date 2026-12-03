package composer_test

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/egoist/mygo/ui"
)

type promptActions struct {
	owner
	sends int
}

func (a *promptActions) Send(composer.Message) { a.sends++ }

func TestSuggestionAndStarterCapsulesFillWithoutSending(t *testing.T) {
	for _, prompt := range []string{"Show a smaller example", "Outline a plan"} {
		t.Run(prompt, func(t *testing.T) {
			state, actions := composer.New(""), &promptActions{}
			ctx := &composer.Context{Docked: true, Prompts: []string{prompt}, DefaultModelLabel: "Model"}
			tt := trayOf(state, actions, "en", func() *composer.Context { return ctx })
			button, ok := tt.AccessByRole(ui.RoleButton, prompt)
			if !ok {
				t.Fatal("prompt capsule is missing")
			}
			tt.ClickAt(button.Bounds.X+button.Bounds.W/2, button.Bounds.Y+button.Bounds.H/2)
			settle(tt)
			field, ok := tt.AccessByRole(ui.RoleTextField, i18n.In("en", "composer"))
			if state.Draft != prompt || actions.sends != 0 || !ok || !field.Focused {
				t.Fatalf("click: draft=%q sends=%d editor focused=%v", state.Draft, actions.sends, ok && field.Focused)
			}
			if _, ok := tt.AccessByRole(ui.RoleButton, prompt); ok {
				t.Fatal("capsule remained visible over a filled draft")
			}
			tt.Type(" next")
			if state.Draft != prompt+" next" {
				t.Fatalf("caret didn't land at the end of the prompt: %q", state.Draft)
			}
		})
	}
}

func TestSuggestionCapsulesDoNotInterruptDraftOrQueue(t *testing.T) {
	const prompt = "Explain the trade-offs"
	for _, tc := range []struct {
		name  string
		setup func(*composer.State, *composer.Context)
	}{
		{"draft", func(s *composer.State, _ *composer.Context) { s.Draft = "My own draft" }},
		{"read-only", func(_ *composer.State, c *composer.Context) { c.Readonly = true }},
		{"running", func(s *composer.State, _ *composer.Context) { s.Running = true }},
		{"queued", func(_ *composer.State, c *composer.Context) { c.Queue = []composer.Queued{{ID: "pending"}} }},
		{"outgoing", func(_ *composer.State, c *composer.Context) { c.Outgoing = &composer.Queued{ID: "pending"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, ctx := composer.New(""), &composer.Context{Docked: true, Prompts: []string{prompt}}
			tc.setup(state, ctx)
			tt := trayOf(state, &promptActions{}, "en", func() *composer.Context { return ctx })
			if _, ok := tt.AccessByRole(ui.RoleButton, prompt); ok {
				t.Fatal("prompt capsule was not hidden")
			}
		})
	}
}
