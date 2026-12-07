package kit

import (
	"embed"
	"sync"

	"github.com/egoist/mygo/ui"
)

//go:embed portraits/ow-*.png
var botPortraitAssets embed.FS

// Only canonical IDs from the catalog reach this cache. In particular, older
// seeds share the bitmap of their mapped portrait rather than adding entries.
var botPortraitBitmaps sync.Map

func botPortraitBitmap(id string) *ui.Bitmap {
	if cached, ok := botPortraitBitmaps.Load(id); ok {
		return cached.(func() *ui.Bitmap)()
	}
	decode, _ := botPortraitBitmaps.LoadOrStore(id, sync.OnceValue(func() *ui.Bitmap {
		raw, err := botPortraitAssets.ReadFile("portraits/" + id + ".png")
		if err != nil {
			panic(err)
		}
		bitmap, err := ui.DecodeBitmap(raw)
		if err != nil {
			panic(err)
		}
		return bitmap
	}))
	return decode.(func() *ui.Bitmap)()
}

func botPortrait(c *ui.Context, id string, size float32) ui.Element {
	return ui.Box(c).Size(size, size).Shrink(0).Radius(size / 2).Clip().Children(func() {
		ui.Image(c, botPortraitBitmap(id)).Fill().Fit(ui.Contain)
	})
}
