package conversation_test

import (
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func TestTurnMenusFollowInputSpeaker(t *testing.T) {
	for _, tc := range []struct {
		name, speaker        string
		notice, readOnly     bool
		edit, retry, history bool
	}{
		{name: "ordinary user turn", edit: true, retry: true, history: true},
		{name: "user addressing a Bot", speaker: "user", edit: true, retry: true, history: true},
		{name: "Bot input", speaker: "bot", history: true},
		{name: "system input", speaker: "system", history: true},
		{name: "legacy notice", notice: true},
		{name: "read-only session", speaker: "user", readOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := answered("turn", "The original message", "The reply")
			if tc.speaker != "" {
				turn.InputSpeaker = conversation.Speaker{Kind: tc.speaker, ID: "speaker", Name: "Speaker"}
				turn.Reply.Speaker = conversation.Speaker{Kind: "bot", ID: "responder", Name: "Responder"}
			}
			turn.Reply.Status, turn.Reply.Notice = conversation.Failed, tc.notice
			turn.Controls.ReadOnly = tc.readOnly
			actions := &recorder{turns: []conversation.Turn{turn}}
			state := conversation.New()
			tt := ui.NewTester(func(c *ui.Context) {
				theme.Apply(c, "", theme.Light)
				ui.Column(c).Fill().Children(func() {
					conversation.View(c, state, "session", actions.turns, &conversation.Session{ReadOnly: tc.readOnly}, actions)
				})
			}, 660, 400)
			tt.SetLocale("en")
			tt.Frame()
			tt.Frame()

			label := func(key string) string { return i18n.In("en", key) }
			for key, want := range map[string]bool{
				"message_edit": tc.edit, "chat_retry": tc.retry, "chat_fork": tc.history,
				"turn_copy": true, "reader_read": true, "more": true,
			} {
				if _, got := tt.Access(label(key)); got != want {
					t.Errorf("footer %q visible = %t, want %t", key, got, want)
				}
			}
			if err := tt.RightClick(turn.User); err != nil {
				t.Fatal(err)
			}
			menu := tt.Menu()
			if !slices.Contains(menu, "Copy") || !slices.Contains(menu, "Select All") {
				t.Errorf("the platform's selection actions are missing: %q", menu)
			}
			edit := label("message_edit")
			if got := slices.Contains(menu, edit); got != tc.edit {
				t.Errorf("menu %q has Edit = %t, want %t", menu, got, tc.edit)
			}
			if tc.edit {
				if err := tt.ChooseMenuItem(edit); err != nil {
					t.Fatal(err)
				}
			}
			if got := actions.turns[0].Editing != nil; got != tc.edit {
				t.Errorf("editor opened = %t, want %t", got, tc.edit)
			}
		})
	}
}
