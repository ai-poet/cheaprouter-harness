package conversation

import (
	_ "embed"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/caelyreth/untie"
	untiemygo "github.com/caelyreth/untie/contrib/mygo"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/markdown"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// Math in replies is typeset natively by Untie (no WebView).

// mathFont is Latin Modern Math 1.959, the OpenType MATH font formulas are
// set in, under the GUST Font License (LICENSE-LATIN-MODERN-MATH). Untie
// rejects STIX Two Math 2.13: it reads that font's MathKern table as truncated.
//
//go:embed math.otf
var mathFont []byte

// mathCache is how many laid out formulas Untie keeps; a formula being
// streamed adds one for each partial source that reads.
const mathCache = 512

// cjkFallback is the system CJK face formulas fall back to for Chinese text
// inside math (\text{…} or bare CJK). Latin Modern Math has no CJK glyphs, so
// without it those glyphs render as missing-glyph boxes.
type cjkFallbackFace struct {
	face untie.FontFace
	ok   bool
}

var cjkFallback = sync.OnceValue(func() cjkFallbackFace {
	for _, path := range cjkFontPaths() {
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 {
			continue
		}
		// A collection holds several faces; the first valid face renders CJK.
		maxIndex := 1
		if ext := strings.ToLower(filepath.Ext(path)); ext == ".ttc" || ext == ".otc" {
			maxIndex = 8
		}
		for index := 0; index < maxIndex; index++ {
			face := untie.FontFace{ID: "cjk-fallback", Bytes: data, Index: index}
			if _, err := untie.LoadFontSet(untie.FontSetConfig{Math: untie.FontFace{Bytes: mathFont}, Fallbacks: []untie.FontFace{face}}); err != nil {
				continue
			}
			return cjkFallbackFace{face: face, ok: true}
		}
	}
	return cjkFallbackFace{}
})

// cjkFontPaths lists the system CJK font candidates, with
// CHEAPROUTER_CJK_FONT taking precedence when set.
func cjkFontPaths() []string {
	var paths []string
	if custom := strings.TrimSpace(os.Getenv("CHEAPROUTER_CJK_FONT")); custom != "" {
		paths = append(paths, custom)
	}
	switch runtime.GOOS {
	case "darwin":
		paths = append(paths,
			"/System/Library/Fonts/PingFang.ttc",
			"/System/Library/Fonts/Hiragino Sans GB.ttc",
			"/System/Library/Fonts/STHeiti Light.ttc",
			"/Library/Fonts/Arial Unicode.ttf",
		)
	case "windows":
		windowsDir := os.Getenv("WINDIR")
		if windowsDir == "" {
			windowsDir = `C:\Windows`
		}
		paths = append(paths,
			filepath.Join(windowsDir, "Fonts", "msyh.ttc"),
			filepath.Join(windowsDir, "Fonts", "msyh.ttf"),
			filepath.Join(windowsDir, "Fonts", "simhei.ttf"),
			filepath.Join(windowsDir, "Fonts", "simsun.ttc"),
		)
	default:
		paths = append(paths,
			"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/opentype/noto/NotoSansCJKsc-Regular.otf",
			"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc",
			"/usr/share/fonts/truetype/wqy/wqy-microhei.ttc",
			"/usr/share/fonts/opentype/noto/NotoSerifCJK-Regular.ttc",
		)
	}
	return paths
}

// mathFontSet loads Latin Modern Math with a CJK fallback face when the host
// provides one, so Chinese text inside formulas typesets instead of boxes.
func mathFontSet() (*untie.FontSet, error) {
	if fallback := cjkFallback(); fallback.ok {
		return untie.LoadFontSet(untie.FontSetConfig{
			Math:      untie.FontFace{Bytes: mathFont},
			Fallbacks: []untie.FontFace{fallback.face},
		})
	}
	return untie.LoadMathFont(mathFont)
}

// mathRenderer is the one renderer of the process, made on first use: its layouts
// carry no color, so light and dark and every conversation share them.
var mathRenderer = sync.OnceValue(func() *untiemygo.Renderer {
	fonts, err := mathFontSet()
	if err != nil {
		slog.Error("math font unreadable", "error", err)
		return nil
	}
	r, err := untiemygo.New(fonts, untiemygo.Options{CacheEntries: mathCache})
	if err != nil {
		slog.Error("math renderer unavailable", "error", err)
		return nil
	}
	return r
})

// Register the Markdown syntax without loading the math font until a formula
// actually enters the layout. Most coding transcripts never need the font.
func bindMath(o *markdown.Options) {
	if o.Math != nil {
		return
	}
	if o.Extensions == 0 {
		o.Extensions = parser.Default
	}
	o.Extensions |= parser.ExtMath | parser.ExtDollarMath
	o.Math = func(c *ui.Context, source string) {
		if renderer := mathRenderer(); renderer != nil {
			renderer.DisplayMath(c, source)
		} else {
			ui.Text(c, source)
		}
	}
	o.InlineMath = func(source string, size float32) (markdown.InlineObject, bool) {
		return mathRenderer().InlineMath(source, size)
	}
}
