package live

import (
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestNoticeToastReplacesOnlySameSessionAndKind(t *testing.T) {
	root := &Runtime{App: &shell.App{Settings: &settings.State{Model: &settings.Model{}}}}
	window := closeTestWindow(root)
	first, second := protocol.NewSessionID().String(), protocol.NewSessionID().String()
	present := func(id, session string, kind viewmodel.NoticeKind, message string) {
		root.PresentNotice(&viewmodel.Notice{ID: id, Kind: kind, Title: "Waiting", Message: message, Session: session})
	}
	present("a1", first, viewmodel.NoticeApproval, "Original approval")
	present("b1", second, viewmodel.NoticeApproval, "Other approval")
	window.Frame()
	window.Advance(500 * time.Millisecond)
	if !window.HasText("Original approval") || !window.HasText("Other approval") {
		t.Fatalf("approvals for two sessions did not both appear: %q", window.Texts())
	}

	present("a2", first, viewmodel.NoticeApproval, "Latest approval")
	window.Frame()
	window.Advance(500 * time.Millisecond)
	if window.HasText("Original approval") || !window.HasText("Latest approval") || !window.HasText("Other approval") {
		t.Fatalf("the latest approval did not replace only its own session: %q", window.Texts())
	}

	present("q1", first, viewmodel.NoticeInput, "Input needed")
	window.Frame()
	window.Advance(500 * time.Millisecond)
	if !window.HasText("Latest approval") || !window.HasText("Other approval") || !window.HasText("Input needed") {
		t.Fatalf("the input notice replaced an approval: %q", window.Texts())
	}
}
