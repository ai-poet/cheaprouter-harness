package kit

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/markdown"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/egoist/mygo/ui"
)

func TestMarkdownFileBodySize(t *testing.T) {
	t.Parallel()
	var file, chat *markdown.Theme
	tester := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Dark)
		file, chat = MarkdownTheme(c, MarkdownFile), MarkdownTheme(c, Chat)
	}, 320, 120)
	tester.SetLocale("en")
	tester.Frame()
	if file == nil || chat == nil || file.FontSize != MarkdownBodyFont || file.LineHeight != 1.75 || chat.FontSize != RowFont {
		t.Fatalf("file body %v/%v, chat %v", file.FontSize, file.LineHeight, chat.FontSize)
	}
}
