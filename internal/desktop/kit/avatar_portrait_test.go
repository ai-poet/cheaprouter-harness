package kit

import (
	"bytes"
	"image/png"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestBotAvatarAssetsMatchCatalog(t *testing.T) {
	entries, err := botPortraitAssets.ReadDir("portraits")
	if err != nil {
		t.Fatal(err)
	}
	ids := protocol.BotAvatarChoices()
	if len(entries) != len(ids) {
		t.Fatalf("portrait assets = %d, catalog = %d", len(entries), len(ids))
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("duplicate portrait %s", id)
		}
		seen[id] = true
		raw, err := botPortraitAssets.ReadFile("portraits/" + id + ".png")
		if err != nil {
			t.Fatal(err)
		}
		config, err := png.DecodeConfig(bytes.NewReader(raw))
		if err != nil || config.Width != 512 || config.Height != 512 {
			t.Errorf("portrait %s: %dx%d, %v", id, config.Width, config.Height, err)
		}
	}
}

func TestRoleAvatarRendersGalleryAndLegacyIDs(t *testing.T) {
	render := func(draw func(*ui.Context)) []byte {
		view := ui.NewTesterWith(draw, 48, 48, ui.TesterOptions{})
		view.Frame()
		return view.Image().Pix
	}
	if blank, portrait := render(func(c *ui.Context) {
		ui.Box(c).Size(48, 48)
	}), render(func(c *ui.Context) {
		RoleAvatar(c, "owner", "ow-bear-red-panda", 48)
	}); bytes.Equal(blank, portrait) {
		t.Fatal("static portrait does not render")
	}
	for icon, gallery := range map[string]string{
		"avatar-fox":   "ow-capybara-sandy",
		"bot-cat-teal": "ow-fox-orange",
		"code":         "ow-seal-harbor",
		"":             "ow-seal-harbor",
	} {
		got := render(func(c *ui.Context) { RoleAvatar(c, "owner", icon, 48) })
		want := render(func(c *ui.Context) { RoleAvatar(c, "owner", gallery, 48) })
		if !bytes.Equal(got, want) {
			t.Errorf("role icon %q did not render gallery ID %q", icon, gallery)
		}
	}
}
