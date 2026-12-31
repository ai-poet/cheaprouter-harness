package conversation

import (
	"testing"

	"github.com/caelyreth/untie"
)

// Chinese inside formulas used to fall back to missing-glyph boxes because
// Latin Modern Math has no CJK glyphs. When the host has a CJK font, layout
// must produce no missing-glyph diagnostics for it.
func TestMathFontSetFallsBackToCJK(t *testing.T) {
	if fb := cjkFallback(); !fb.ok {
		t.Skip("no system CJK font available")
	}
	fonts, err := mathFontSet()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := untie.NewEngine(fonts, untie.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{`\text{速度}`, `v=\frac{s}{t}\text{（速度）}`, `\text{中文} + x`} {
		box, err := engine.Layout(untie.ParseTeX(src, untie.Inline, untie.ParseOptions{}), untie.Style{Size: 16})
		if err != nil {
			t.Fatalf("layout %q: %v", src, err)
		}
		for _, diag := range box.Diagnostics {
			if diag.Code == untie.CodeMissingGlyph {
				t.Fatalf("layout %q still has a missing glyph: %+v", src, diag)
			}
		}
	}
}
