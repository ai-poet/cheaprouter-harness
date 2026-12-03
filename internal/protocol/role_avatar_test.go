package protocol

import (
	"slices"
	"testing"
)

func TestBotAvatarCatalog(t *testing.T) {
	ids := BotAvatarChoices()
	if len(ids) != 33 || ids[0] != "ow-fox-orange" || ids[31] != "ow-fox-arctic" || ids[32] != "ow-bear-red-panda" {
		t.Fatalf("unexpected gallery or seed boundary: %v", ids)
	}
	for _, id := range ids {
		if !ValidBotAvatar(id) || ResolveBotAvatar(id) != id {
			t.Errorf("gallery ID %q does not resolve to itself", id)
		}
	}
	ids[0] = "ow-invented"
	if ValidBotAvatar(ids[0]) || slices.Contains(BotAvatarChoices(), ids[0]) {
		t.Fatal("mutating gallery choices changed the catalog")
	}
}

func TestBotAvatarCompatibility(t *testing.T) {
	for _, shape := range botAvatarShapes {
		for _, color := range botAvatarColors {
			id := "bot-" + shape + "-" + color
			if !ValidBotAvatar(id) || !slices.Contains(botPortraitIDs, ResolveBotAvatar(id)) {
				t.Errorf("invalid compatibility ID %q", id)
			}
		}
	}
	for icon, want := range map[string]string{
		"bot-droid-blue": "ow-chinchilla-gray", "bot-cat-teal": "ow-fox-orange",
		"avatar-fox": "ow-capybara-sandy", "ow-bear-red-panda": "ow-bear-red-panda",
		"bot-cat-black": "", "bot-unknown-teal": "", "bot-cat-teal-blue": "",
		"ow-invented": "", "code": "", "avatar-Fox": "", "": "",
	} {
		if got := ResolveBotAvatar(icon); got != want {
			t.Errorf("ResolveBotAvatar(%q) = %q, want %q", icon, got, want)
		}
	}
	for seed, want := range map[string]string{"": "ow-owl-barn", "owner": "ow-seal-harbor", "\u96ea": "ow-owl-barn"} {
		if got := BotAvatarFor(seed); got != want {
			t.Errorf("BotAvatarFor(%q) = %q, want %q", seed, got, want)
		}
	}
}
