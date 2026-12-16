package conversation

import (
	"image"
	"math"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func TestGeneratedImagePreviewOnlyInAnswer(t *testing.T) {
	for _, test := range []struct {
		name, tool string
		answer     bool
		want       int
	}{
		{"completed generation", "generate_image", true, 1},
		{"generation still processing", "generate_image", false, 0},
		{"screenshot details", "take_screenshot", true, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			picture := Image{ID: "picture", Name: "result.png", Reference: "call/0", Width: 80, Height: 60,
				Source: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 80, 60)))}
			call := Call{ID: "call", Name: test.tool, Label: "Inspect execution", Output: &Output{
				Text: "Execution parameters and status", Images: []Image{picture},
			}}
			state := New()
			tester := ui.NewTester(func(c *ui.Context) {
				theme.Apply(c, "", theme.Light)
				ui.Column(c).Fill().Children(func() {
					state.row(c.Key("process"), call)
					if test.answer {
						state.thumbnails(c.Key("answer"), "answer-images", []Image{picture}, false)
					}
				})
			}, 900, 700)
			tester.SetLocale("en")
			tester.Frame()
			if err := tester.Click(call.Label); err != nil {
				t.Fatal(err)
			}
			tester.Frame()
			tester.Frame()
			if !tester.HasText(call.Output.Text) {
				t.Fatal("execution details disappeared with the generated preview")
			}
			count := 0
			for _, item := range tester.AccessAll() {
				if item.Role == ui.RoleButton && item.Name == picture.Name {
					count++
				}
			}
			if count != test.want {
				t.Fatalf("visible pictures = %d, want %d", count, test.want)
			}
			if len(call.Output.Images) != 1 || call.Output.Images[0].Reference != picture.Reference || call.Output.Images[0].Source != picture.Source {
				t.Fatal("hiding the execution preview changed its canonical view references")
			}
		})
	}
}

func TestGeneratedImageListGridAndSingleFallback(t *testing.T) {
	src := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 160, 120)))
	first := Image{ID: "img-1", Name: "first.png", Width: 160, Height: 120, Source: src}
	second := Image{ID: "img-2", Name: "second.png", Width: 160, Height: 120, Source: src}

	t.Run("multiple generated images use equal-width row and open viewer", func(t *testing.T) {
		state := New()
		state.renderSession = "session"
		tester := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			ui.Column(c).Fill().Children(func() {
				state.imageList(c, "gen-multi", []Image{first, second}, false, true)
			})
		}, 720, 480)
		tester.Frame()
		tester.Frame()
		a, okA := tester.AccessByRole(ui.RoleButton, first.Name)
		b, okB := tester.AccessByRole(ui.RoleButton, second.Name)
		if !okA || !okB {
			t.Fatalf("missing generated grid buttons: a=%v b=%v", okA, okB)
		}
		const wantW = 355.0
		if math.Abs(float64(a.Bounds.W-wantW)) > 1.5 || math.Abs(float64(b.Bounds.W-wantW)) > 1.5 {
			t.Fatalf("generated grid widths = %.2f, %.2f; want %.2f", a.Bounds.W, b.Bounds.W, wantW)
		}
		if math.Abs(float64(b.Bounds.X-(a.Bounds.X+a.Bounds.W+10))) > 1.5 || math.Abs(float64(a.Bounds.Y-b.Bounds.Y)) > 1 {
			t.Fatalf("generated grid positions misaligned: a=%+v b=%+v", a.Bounds, b.Bounds)
		}
		tester.ClickAt(b.Bounds.X+b.Bounds.W/2, b.Bounds.Y+b.Bounds.H/2)
		tester.Frame()
		v := state.viewOf("session")
		if !v.Open || len(v.Images) != 2 || v.Index != 1 {
			t.Fatalf("clicking generated grid item opened viewer %+v, want open index 1 of 2", v)
		}
	})

	t.Run("generated ImagesBlock renders equal-width grid", func(t *testing.T) {
		state := New()
		tester := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			ui.Column(c).Fill().Children(func() {
				state.blocks(c, "turn", []Block{{Kind: ImagesBlock, Generated: true, Images: []Image{first, second}}}, false, PhaseNone, &childRowActions{})
			})
		}, 720, 480)
		tester.Frame()
		tester.Frame()
		a, okA := tester.AccessByRole(ui.RoleButton, first.Name)
		b, okB := tester.AccessByRole(ui.RoleButton, second.Name)
		if !okA || !okB {
			t.Fatalf("missing generated grid buttons: a=%v b=%v", okA, okB)
		}
		if math.Abs(float64(a.Bounds.W-b.Bounds.W)) > 1.5 || a.Bounds.Y != b.Bounds.Y {
			t.Fatalf("generated ImagesBlock was not laid out as a grid: a=%+v b=%+v", a.Bounds, b.Bounds)
		}
	})

	t.Run("single generated image keeps thumbnail size", func(t *testing.T) {
		state := New()
		state.renderSession = "session"
		tester := ui.NewTester(func(c *ui.Context) {
			theme.Apply(c, "", theme.Light)
			ui.Column(c).Fill().Children(func() {
				state.imageList(c, "gen-single", []Image{first}, false, true)
			})
		}, 720, 480)
		tester.Frame()
		a, ok := tester.AccessByRole(ui.RoleButton, first.Name)
		if !ok || math.Abs(float64(a.Bounds.W-160)) > 1.5 || math.Abs(float64(a.Bounds.H-120)) > 1.5 {
			t.Fatalf("single generated image bounds = %+v (ok=%v), want 160x120 thumbnail", a.Bounds, ok)
		}
	})
}
