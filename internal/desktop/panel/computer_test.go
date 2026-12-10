package panel

import (
	"image"
	"image/color"
	"math"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func TestCanvasClickNormLetterboxingAndZoom(t *testing.T) {
	// Container 400x400 with 800x400 (2:1) image -> at 1.0x fitted is 400x200 centered vertically (Y: 120..320).
	bounds := ui.Rect{X: 10, Y: 20, W: 400, H: 400}
	if _, _, ok := canvasClickNorm(bounds, 800, 400, 1, 0, 0, 210, 50); ok {
		t.Fatal("click in top letterbox bar should be ignored")
	}
	nx, ny, ok := canvasClickNorm(bounds, 800, 400, 1, 0, 0, 210, 220)
	if !ok {
		t.Fatal("expected center click to hit image")
	}
	if math.Abs(nx-0.5) > 0.01 || math.Abs(ny-0.5) > 0.01 {
		t.Fatalf("center click = (%.3f, %.3f), want (0.5, 0.5)", nx, ny)
	}

	// At 2.0x zoom with panX=+100, rendered rect is 800x400 centered at (210+100, 220) -> X: -90..710, Y: 20..420.
	// Clicking canvas center (210, 220) corresponds to (210 - (-90)) / 800 = 300/800 = 0.375.
	nx, ny, ok = canvasClickNorm(bounds, 800, 400, 2, 100, 0, 210, 220)
	if !ok {
		t.Fatal("expected zoomed center click to hit image")
	}
	if math.Abs(nx-0.375) > 0.01 || math.Abs(ny-0.5) > 0.01 {
		t.Fatalf("zoomed click = (%.3f, %.3f), want (0.375, 0.5)", nx, ny)
	}
}

func TestRenderComputerPanelStates(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	img.Set(0, 0, color.RGBA{R: 50, G: 100, B: 150, A: 255})
	bmp := ui.NewBitmap(img)
	defer bmp.ReleasePixels()

	pausedToggled := false

	state := &State{
		Live: true,
		Data: &preview.Workspace{},
		ComputerView: ComputerCanvasView{
			Zoom:     2.0,
			PanX:     20,
			WindowID: "w-1",
		},
		ComputerActions: &ComputerActions{
			State: func() ComputerSnapshot {
				return ComputerSnapshot{
					Available:        true,
					Enabled:          true,
					Local:            true,
					SelectedWindowID: "w-1",
					SelectedApp:      "Safari",
					Windows: []ComputerWindow{
						{ID: "w-1", App: "Safari", Title: "Docs", Width: 800, Height: 600},
					},
					Frame:          bmp,
					FrameWidth:     200,
					FrameHeight:    100,
					AIActive:       true,
					HighlightX:     0.5,
					HighlightY:     0.5,
					HighlightUntil: time.Now().Add(time.Second),
				}
			},
			TogglePause: func() { pausedToggled = true },
		},
	}

	tt := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		state.computer(c)
	}, 520, 600)
	tt.SetLocale("en")
	tt.Frame()

	if !tt.HasText("AI controlling window") {
		t.Fatal("expected clean localized AI status label in status bar")
	}
	for _, hidden := range []string{"Scroll down", "Refresh windows", "Take over"} {
		if _, ok := tt.AccessByRole(ui.RoleButton, hidden); ok {
			t.Fatalf("button %q should not appear in the minimal bottom bar", hidden)
		}
	}
	clickButton := func(label string) {
		t.Helper()
		if _, ok := tt.AccessByRole(ui.RoleButton, label); !ok {
			t.Fatalf("missing button %q", label)
		}
		tt.Click(label)
		tt.Frame()
	}
	if !tt.HasText("200%") {
		t.Fatal("expected visible 200% zoom reset text in status bar")
	}
	clickButton("200%")
	if state.ComputerView.Zoom != 1.0 || state.ComputerView.PanX != 0 {
		t.Fatalf("expected 200%% click to reset zoom, got %+v", state.ComputerView)
	}
	clickButton("Pause")
	if !pausedToggled {
		t.Fatal("Pause click did not invoke TogglePause")
	}
}

func TestComputerPanelHiddenFromMenuOpensOnDemand(t *testing.T) {
	state := &State{Live: true, Data: &preview.Workspace{}}
	if state.lists(Computer) {
		t.Fatal("expected panel.Computer to be hidden from launcher and '+' menu")
	}
	tab := Tab{Kind: Computer}
	if !tab.valid() {
		t.Fatal("expected panel.Computer to remain a valid on-demand tab")
	}
	state.Show(tab)
	if state.Active != tab {
		t.Fatalf("expected panel.Computer tab to activate on demand, got %+v", state.Active)
	}
	closedVisibility := true
	state.ComputerActions = &ComputerActions{
		SetVisible: func(v bool) { closedVisibility = v },
	}
	state.Close(tab)
	if closedVisibility {
		t.Fatal("closing computer tab did not notify SetVisible(false)")
	}
}
