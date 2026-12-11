package conversation

import (
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func TestToolRowsKeepExecutionInput(t *testing.T) {
	const command = "go test ./internal/node/agent/..."
	const raw = `{"error":"process exited with code 2","stdout":"original output"}`
	for _, test := range []struct {
		name string
		call Call
	}{
		{"failed", Call{Failed: true}},
		{"denied", Call{State: Denied, Warning: true}},
		{"interrupted", Call{State: StateInterrupted, Warning: true}},
		{"not_executed", Call{State: NotExecuted, Warning: true}},
		{"tool_failure", Call{Warning: true}},
		{"background", Call{Background: &Background{Outcome: OutcomeFailed, Waiting: true}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			call := test.call
			call.ID, call.Name, call.Label, call.Icon = "command", "command", "Command", "square-terminal"
			call.Detail, call.Code = command, true
			call.Error = i18n.In("zh-CN", "tool_failed")
			call.Output = &Output{Text: raw}
			state := New()
			var status ui.Color
			var danger, warning ui.Color
			tester := ui.NewTester(func(c *ui.Context) {
				theme.Apply(c, "", theme.Light)
				palette := theme.Of(c)
				status, danger, warning = rowColor(palette, call), palette.Danger, palette.Warning
				state.row(c, call)
			}, 900, 300)
			tester.SetLocale("zh-CN")
			tester.Frame()
			if !tester.HasText("Command") || !tester.HasText(command) || tester.HasText(raw) {
				t.Fatalf("row lost its execution input or has the wrong default disclosure: %q", tester.Texts())
			}
			for _, key := range []string{"tool_failed", "approval_rejected", "tool_interrupted", "tool_not_executed", "background_result_waiting"} {
				if tester.HasText(i18n.In("zh-CN", key)) {
					t.Fatalf("tool row contains result status %s: %q", key, tester.Texts())
				}
			}
			if call.Failed && status != danger || (call.Warning || call.State != StateNone || call.Background != nil) && status != warning {
				t.Fatal("hiding status text changed the failure or warning color")
			}
			if err := tester.Click("Command"); err != nil {
				t.Fatal(err)
			}
			tester.Frame()
			if !tester.HasText(raw) || !tester.HasText(command) || tester.HasText(call.Error) {
				t.Fatalf("expanded output changed the original result or replaced the execution input: %q", tester.Texts())
			}
		})
	}
}

func TestToolFailureDetailsRemainAvailable(t *testing.T) {
	const failure = "process exited with code 2"
	call := Call{ID: "failure", Name: "command", Label: "Command", Detail: "go test ./...", Failed: true, Error: failure, Output: &Output{Failure: failure}}
	state := New()
	tester := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		state.row(c, call)
	}, 900, 300)
	tester.Frame()
	if tester.HasText(failure) || !tester.HasText(call.Detail) {
		t.Fatalf("failed row did not show just its input: %q", tester.Texts())
	}
	if err := tester.Click("Command"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if !tester.HasText(failure) || !tester.HasText(call.Detail) {
		t.Fatalf("opening the failed row lost its input or message: %q", tester.Texts())
	}
	if err := tester.Click("Command"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if tester.HasText(failure) || !tester.HasText(call.Detail) {
		t.Fatalf("collapsing the failure changed its command: %q", tester.Texts())
	}
	if err := tester.Click("Command"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if !tester.HasText(failure) {
		t.Fatalf("original failure cannot be opened: %q", tester.Texts())
	}
}

func TestFailureToneKeepsRoutineToolErrorsMuted(t *testing.T) {
	var toolColor, runtimeColor, muted, danger ui.Color
	tester := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Dark)
		p := theme.Of(c)
		muted, danger = p.MutedForeground, p.Danger
		toolColor = failureTone(c, &Output{Failure: "old text was not found", ToolFailure: true})
		runtimeColor = failureTone(c, &Output{Failure: "runtime crash"})
	}, 400, 120)
	tester.Frame()
	if toolColor != muted {
		t.Fatalf("routine tool failure tone = %v, want muted %v", toolColor, muted)
	}
	if runtimeColor != danger {
		t.Fatalf("runtime failure tone = %v, want danger %v", runtimeColor, danger)
	}
}

// An open command row shows the command's own output and nothing the
// application wrote about its state, whatever that state is.
func TestToolCommandShowsOnlyOutput(t *testing.T) {
	for _, test := range []struct {
		name       string
		status     Background
		historical bool
	}{
		{"completed", Background{Outcome: OutcomeCompleted}, false},
		{"nonzero exit", Background{Outcome: OutcomeFailed, Exit: new(1), Waiting: true}, false},
		{"historical completion", Background{Outcome: OutcomeCompleted, Exit: new(0)}, true},
		{"historical nonzero exit", Background{Outcome: OutcomeFailed, Exit: new(1)}, true},
		{"running", Background{Running: true}, false},
		{"failed, result waiting", Background{Outcome: OutcomeFailed, Waiting: true}, false},
		{"timed out", Background{Outcome: OutcomeTimedOut}, false},
		{"stopped", Background{Outcome: OutcomeStopped}, false},
		{"unknown", Background{Outcome: OutcomeUnknown}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			call := Call{ID: "command", Label: "Command"}
			const text = "command result"
			if test.historical {
				call.BackgroundDetail = func() BackgroundDetail {
					return BackgroundDetail{Output: &Output{Text: text, Command: true}}
				}
			} else {
				test.status.Preview = text
				call.Background = &test.status
			}
			state := New()
			tester := ui.NewTester(func(c *ui.Context) {
				theme.Apply(c, "", theme.Light)
				state.row(c, call)
			}, 900, 300)
			tester.SetLocale("zh-CN")
			tester.Frame()
			if tester.HasText(text) {
				t.Fatalf("a command that exited opened on its own: %q", tester.Texts())
			}
			if err := tester.Click("Command"); err != nil {
				t.Fatal(err)
			}
			tester.Frame()
			if got := tester.Texts(); !slices.Equal(got, []string{"Command", text, i18n.In("zh-CN", "tool_copy")}) {
				t.Fatalf("expanded command should show only its output: %q", got)
			}
		})
	}
}

func TestFoldedToolImageIsResolvedOnlyWhenShown(t *testing.T) {
	call := Call{ID: "image-tool", Name: "read_file", Label: "Read file", Output: &Output{Images: []Image{{ID: "attachment", Name: "result.png"}}}}
	state := New()
	var reads int
	state.resolveImage = func(image Image) Image { reads++; return image }
	tester := ui.NewTester(func(c *ui.Context) { theme.Apply(c, "", theme.Light); state.row(c, call) }, 640, 400)
	tester.Frame()
	if reads != 0 {
		t.Fatal("folded tool requested its bitmap")
	}
	if err := tester.Click("Read file"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if reads == 0 {
		t.Fatal("open tool did not request its bitmap")
	}
	if err := tester.Click("Read file"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	before := reads
	tester.Frame()
	if reads != before {
		t.Fatal("closed tool kept requesting its bitmap")
	}
}
