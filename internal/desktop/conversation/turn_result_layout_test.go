package conversation

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func TestWaitingChildrenBelowTimedStatusWithoutAnswer(t *testing.T) {
	for _, waiting := range []int{1, 2} {
		s := New()
		turn := Turn{ID: "t", User: "Request", Reply: Reply{
			Status: Running, Phase: WaitingChildren, Waiting: waiting, Elapsed: 9*time.Minute + 6*time.Second,
		}}
		tt := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Dark)
			s.turn(c, "session", 0, &turn, 1, &Session{}, still{})
		}, 720, 300)
		tt.SetLocale("en")
		tt.Frame()
		header, h := tt.Find(i18n.In("en", "chat_running"))
		elapsed, e := tt.Find(Elapsed(turn.Reply.Elapsed))
		label := "turn_waiting_child"
		if waiting > 1 {
			label = "turn_waiting_children"
		}
		phase, p := tt.Find(i18n.In("en", label, "count", waiting))
		rowOffset := header.Y - elapsed.Y
		// Compare row centres, not text-box tops: LevelSpan aligns the phase
		// label's capitals while the status uses its centred line box, whose
		// metrics differ between platform fonts. The phase mark's row is one
		// 24-DIP row, an 8-DIP gap, a 1-DIP divider and another 8-DIP gap below status.
		phaseRow := false
		for _, item := range tt.AccessAll() {
			b := item.Bounds
			if item.Role != ui.RoleProgress || item.Offscreen || b.W != 16 || b.H != 16 || b.X+b.W+8 != phase.X {
				continue
			}
			got := float64(b.Y + b.H/2 - (header.Y + header.H/2))
			want := float64(rowHeight(14) + 17)
			phaseRow = phaseRow || math.Abs(got-want) < 0.01
		}
		if !h || !e || !p || rowOffset < -4 || rowOffset > 4 || phase.Y < header.Y+header.H || !phaseRow {
			t.Fatalf("waiting=%d: header %v, elapsed %v, phase %v, aligned row %v: %v", waiting, header, elapsed, phase, phaseRow, tt.Texts())
		}
	}
}

// The initial model activity belongs on its own line. Once the first
// output arrives it leaves no empty row ahead of the reply, and thinking
// states trail after the streamed answer instead of sitting above it.
func TestModelPhaseBelowStatus(t *testing.T) {
	for _, phase := range []Phase{PhaseNone, Thinking, AwaitingResponse, Generating} {
		s := New()
		turn := Turn{ID: "t", User: "Request", Reply: Reply{Status: Running, Phase: phase, Elapsed: 5 * time.Second}}
		tt := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Dark)
			s.turn(c, "session", 0, &turn, 1, &Session{}, still{})
		}, 720, 300)
		tt.SetLocale("zh-CN")
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()
		label := "turn_thinking"
		if phase == AwaitingResponse {
			label = "turn_awaiting_response"
		} else if phase == Generating {
			label = "turn_generating"
		}
		header, h := tt.Find(i18n.In("zh-CN", "chat_running"))
		elapsed, e := tt.Find("5s")
		initialActivity, a := tt.Find(i18n.In("zh-CN", label))
		rowOffset := header.Y - elapsed.Y
		if !h || !e || !a || rowOffset < -4 || rowOffset > 4 || initialActivity.Y < header.Y+header.H {
			t.Fatalf("phase %v: header %v, elapsed %v, activity %v: %v", phase, header, elapsed, initialActivity, tt.Texts())
		}
		turn.Reply.Blocks = []Block{{Kind: TextBlock, Text: "Earlier"}}
		tt.Frame()
		answer, ok := tt.Find("Earlier")
		if !ok {
			answer, ok = tt.Find("Ear")
		}
		activity, a := tt.Find(i18n.In("zh-CN", label))
		wantTrailing := phase == PhaseNone || phase == Thinking
		if !ok || answer.Y > initialActivity.Y+initialActivity.H {
			t.Fatalf("phase %v left space ahead of reply: answer=%v initial=%v texts=%v", phase, answer, initialActivity, tt.Texts())
		}
		if wantTrailing != a || wantTrailing && activity.Y < answer.Y+answer.H {
			t.Fatalf("phase %v trailing activity = %v at %v after answer %v: %v", phase, a, activity, answer, tt.Texts())
		}
	}
}

func TestTrailingModelLineHiddenWhileToolRunning(t *testing.T) {
	s := New()
	turn := Turn{ID: "t", User: "Request", Reply: Reply{
		Status: Running,
		Phase:  Thinking,
		Blocks: []Block{
			{Kind: ToolsBlock, Calls: []Call{{ID: "c1", Name: "read_file", Label: "Read", Running: true}}},
			{Kind: TextBlock, Text: "Partial answer"},
		},
	}}
	tt := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		s.turn(c, "session", 0, &turn, 1, &Session{}, still{})
	}, 720, 360)
	tt.SetLocale("en")
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	thinking := i18n.In("en", "turn_thinking")
	if tt.HasText(thinking) {
		t.Fatalf("trailing model line appeared while a tool is still running: %v", tt.Texts())
	}
	turn.Reply.Blocks[0].Calls[0].Running = false
	tt.Frame()
	answer, hasAnswer := tt.Find("Partial answer")
	activity, hasActivity := tt.Find(thinking)
	if !hasAnswer || !hasActivity || activity.Y < answer.Y+answer.H {
		t.Fatalf("expected trailing model line below answer after tool settled: answer=%v activity=%v texts=%v", answer, activity, tt.Texts())
	}
}

func TestQueuedPhaseDoesNotRepeatStatusLabel(t *testing.T) {
	s := New()
	turn := Turn{ID: "t", User: "Request", Reply: Reply{Status: Queued}}
	tt := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		s.turn(c, "session", 0, &turn, 1, &Session{}, still{})
	}, 720, 240)
	tt.SetLocale("en")
	tt.Frame()
	queued := i18n.In("en", "turn_queued")
	count := strings.Count(strings.Join(tt.Texts(), "\n"), queued)
	if count != 1 {
		t.Fatalf("queued label count = %d, want 1: %v", count, tt.Texts())
	}
	hasIndicator := false
	for _, item := range tt.AccessAll() {
		if item.Role == ui.RoleProgress {
			hasIndicator = true
			break
		}
	}
	if !hasIndicator {
		t.Fatalf("queued phase lost its waiting indicator: %v", tt.Texts())
	}
}
