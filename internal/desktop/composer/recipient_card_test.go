package composer

import (
	"fmt"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func TestBotCardKeyboardAndSpeed(t *testing.T) {
	for _, tc := range []struct {
		width int
		mode  theme.Mode
	}{
		{320, theme.Light},
		{720, theme.Dark},
	} {
		t.Run(fmt.Sprint(tc.width), func(t *testing.T) {
			state := New("")
			bot := &Member{ID: "bot", Name: "Review Bot", Description: "Reviews implementation changes"}
			choice := &MemberModel{Model: "provider/review", Features: map[string]string{}}
			ctx := &Context{FixedTeam: true, Bot: bot, BotModel: choice, DefaultModelLabel: "Default",
				Models: cardTestModels(), SaveBotSpeed: func(speed string) { choice.Features["speed"] = speed }}
			tester := ui.NewTester(func(c *ui.Context) {
				theme.Apply(c, "", tc.mode)
				ui.Column(c).Fill().Padding(24).Justify(ui.End).Children(func() { state.modelChip(c, ctx, nil) })
			}, tc.width, 420)
			tester.SetLocale("en")
			label := i18n.In("en", "composer_model_settings") + ": " + bot.Name
			tester.Frame()
			tester.Key(0, ui.KeyTab)
			if !tester.Focused(label) {
				t.Fatal("Bot chip is not a keyboard focus stop")
			}
			tester.Key(0, ui.KeyEnter)
			tester.Advance(time.Second)
			tester.Frame()
			for _, text := range []string{bot.Name, bot.Description, "Review model"} {
				if !tester.HasText(text) {
					t.Fatalf("card is missing %q: %v", text, tester.Texts())
				}
			}
			speed := i18n.In("en", "composer_feature_ultrafast")
			for range 6 {
				if tester.Focused(speed) {
					break
				}
				tester.Key(0, ui.KeyTab)
				tester.Frame()
			}
			if !tester.Focused(speed) {
				t.Fatal("Ultrafast is not keyboard reachable")
			}
			tester.Key(0, ui.KeyEnter)
			tester.Frame()
			if choice.Features["speed"] != "ultrafast" {
				t.Fatal("Ultrafast did not save the Bot choice")
			}
			tester.Key(0, ui.KeyEscape)
			tester.Frame()
			if state.picker {
				t.Fatal("Escape did not dismiss the Bot card")
			}
		})
	}
}

func TestTeamCardSpeedIsPerMember(t *testing.T) {
	s := New("provider/review")
	s.Team, s.member = "team", "one"
	s.MemberModels = map[string]*MemberModel{
		"one": {Model: s.Model, Effort: 1, Features: map[string]string{"other": "kept"}, InheritFeatures: true},
		"two": {Model: s.Model, Features: map[string]string{"speed": "fast"}},
	}
	team := Team{ID: "team", Name: "Review Team", Description: "Review and test",
		Members: []Member{{ID: "one", Name: "First Bot"}, {ID: "two", Name: "Second Bot"}}}
	ctx := &Context{Models: cardTestModels(), Teams: []Team{team}}
	tester := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Dark)
		ui.Column(c).Fill().Padding(16).Children(func() { s.recipientCard(c, ctx, &team) })
	}, 280, 350)
	tester.SetLocale("en")
	tester.Frame()
	for _, key := range []string{"composer_feature_ultrafast", "composer_feature_off"} {
		if err := tester.Click(i18n.In("en", key)); err != nil {
			t.Fatal(err)
		}
		tester.Frame()
		first, second := s.MemberModels["one"], s.MemberModels["two"]
		expected := "ultrafast"
		if key == "composer_feature_off" {
			expected = ""
		}
		if first.Features["speed"] != expected || first.Features["other"] != "kept" || first.Effort != 1 ||
			!first.Overridden || first.InheritFeatures || second.Features["speed"] != "fast" || len(s.Features) != 0 {
			t.Fatalf("speed changed fields outside the active member: %+v, %+v, %v", first, second, s.Features)
		}
	}
}

func cardTestModels() []Model {
	return []Model{{ID: "provider/review", Name: "Review model", Features: []Feature{{ID: "speed",
		Options: []FeatureOption{{ID: "fast"}, {ID: "ultrafast"}}}}}}
}
