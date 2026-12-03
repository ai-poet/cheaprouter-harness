package conversation

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/egoist/mygo/ui"
)

func TestBotWelcomeHero(t *testing.T) {
	bot := &Bot{ID: "role", Name: "Build helper", Avatar: "avatar-fox"}
	tester := ui.NewTester(func(c *ui.Context) {
		Welcome(c, &State{}, bot, func() { ui.Text(c, "Composer fixture") }, func(string) {})
	}, 300, 480)
	tester.SetLocale("en")
	for range 3 {
		tester.Frame()
	}
	for _, text := range []string{bot.Name, "Composer fixture"} {
		if !tester.HasText(text) {
			t.Fatalf("Bot welcome did not render %q: %v", text, tester.Texts())
		}
	}
	if tester.HasText(i18n.In("en", "welcome_title")) || tester.HasText(i18n.In("en", "welcome_explore")) {
		t.Fatal("the generic welcome was rendered for a Bot")
	}
}
