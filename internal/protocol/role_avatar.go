// Hand-maintained v1 protocol declarations; keep them consistent with the fixtures and tolerance tests.

package protocol

import (
	_ "embed"
	"encoding/json"
	"hash/fnv"
	"slices"
	"strings"
)

// RoleAvatarPrefix starts a role's or a team's icon that names a generated
// avatar: the prefix and the seed the Desktop draws the picture from,
// "avatar-k3f9x2a1".
// Icons stored before the pictures were generated, such as "avatar-fox",
// are seeds as well.
const RoleAvatarPrefix = "avatar-"

// RoleAvatarSeed is the seed of a role icon that names a generated avatar:
// 1 to 32 lowercase ASCII letters and digits after RoleAvatarPrefix.
func RoleAvatarSeed(icon string) (string, bool) {
	if len(icon) <= len(RoleAvatarPrefix) || len(icon) > len(RoleAvatarPrefix)+32 || icon[:len(RoleAvatarPrefix)] != RoleAvatarPrefix {
		return "", false
	}
	seed := icon[len(RoleAvatarPrefix):]
	for _, c := range []byte(seed) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return "", false
		}
	}
	return seed, true
}

// The catalog is shared by store validation and Desktop. Only Desktop embeds
// the PNGs; see third_party_licenses/oneworks-avatar.md for their provenance.
//
//go:embed bot_portraits.json
var botPortraitManifest []byte

var botPortraitIDs, botPortraitSeedCount = loadBotPortraits()

func loadBotPortraits() ([]string, uint32) {
	var manifest struct {
		SeedCount uint32 `json:"seed_count"`
		Presets   []struct {
			ID string `json:"id"`
		} `json:"presets"`
	}
	if err := json.Unmarshal(botPortraitManifest, &manifest); err != nil {
		panic(err)
	}
	if manifest.SeedCount == 0 || manifest.SeedCount > uint32(len(manifest.Presets)) {
		panic("invalid portrait seed range")
	}
	ids := make([]string, len(manifest.Presets))
	for i, preset := range manifest.Presets {
		ids[i] = preset.ID
	}
	return ids, manifest.SeedCount
}

// Keep the original Runeglow identifier vocabulary readable without displaying
// it as gallery choices or changing saved roles.
var botAvatarShapes = [...]string{"droid", "mech", "alien", "cat", "ghost", "cloud", "circle", "square", "hexagon", "triangle", "star", "flower", "drop", "pill", "planet", "spark"}
var botAvatarColors = [...]string{"blue", "violet", "magenta", "pink", "red", "coral", "apricot", "yellow", "lime", "green", "teal", "silver"}

// BotAvatarChoices returns only the static gallery IDs, in upstream order.
func BotAvatarChoices() []string { return slices.Clone(botPortraitIDs) }

// ValidBotAvatar reports whether icon is a gallery ID or a recognized
// compatibility ID. RoleAvatarSeed separately recognizes legacy seeded faces.
func ValidBotAvatar(icon string) bool {
	return slices.Contains(botPortraitIDs, icon) || validLegacyBotAvatar(icon)
}

func validLegacyBotAvatar(icon string) bool {
	rest, ok := strings.CutPrefix(icon, "bot-")
	if !ok {
		return false
	}
	shape, color, ok := strings.Cut(rest, "-")
	return ok && slices.Contains(botAvatarShapes[:], shape) && slices.Contains(botAvatarColors[:], color)
}

// BotAvatarFor maps a seed to a portrait using upstream's FNV-1a over UTF-8
// and its fixed seed range. The gallery can grow outside that range.
func BotAvatarFor(seed string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	return botPortraitIDs[h.Sum32()%botPortraitSeedCount]
}

// ResolveBotAvatar returns the gallery ID of a stored Bot portrait or legacy
// seeded face, or "" if the icon has no portrait.
func ResolveBotAvatar(icon string) string {
	if slices.Contains(botPortraitIDs, icon) {
		return icon
	}
	if seed, ok := RoleAvatarSeed(icon); ok {
		return BotAvatarFor(seed)
	}
	if validLegacyBotAvatar(icon) {
		return BotAvatarFor(icon)
	}
	return ""
}
