package kit

import (
	"hash/fnv"
	"slices"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

// BotAvatarPrefix identifies a stored Runeglow bot avatar ("bot-<shape>-<color>").
const BotAvatarPrefix = "bot-"

// BotAvatarDefaultColor selects a shape's own Runeglow Flat preset color.
const BotAvatarDefaultColor = "default"

// All 21 official Runeglow Flat body shapes in stable order.
var botAvatarShapes = []string{
	"clover", "flower", "triangle", "square", "blob", "ghost", "circle",
	"drop", "star", "droid", "mech", "alien", "hexagon", "cat",
	"cloud", "pill", "pebble", "puddle", "dot", "planet", "spark",
}

// The 16 protocol-compatible shapes accepted by internal/protocol without
// modifying backend validation contracts.
var protocolBotAvatarShapes = []string{
	"droid", "mech", "alien", "cat", "ghost", "cloud", "circle", "square",
	"hexagon", "triangle", "star", "flower", "drop", "pill", "planet", "spark",
}

var botAvatarColors = []string{"blue", "violet", "magenta", "pink", "red", "coral", "apricot", "yellow", "lime", "green", "teal", "silver"}

func BotAvatarShapes() []string              { return slices.Clone(botAvatarShapes) }
func BotAvatarColors() []string              { return slices.Clone(botAvatarColors) }
func BotAvatarID(shape, color string) string { return BotAvatarPrefix + shape + "-" + color }

// ParseBotAvatar parses a Runeglow Flat bot avatar ID ("bot-<shape>-<color>").
func ParseBotAvatar(avatar string) (shape, color string, ok bool) {
	rest, ok := strings.CutPrefix(avatar, BotAvatarPrefix)
	if !ok {
		return "", "", false
	}
	shape, color, ok = strings.Cut(rest, "-")
	if !ok || !slices.Contains(botAvatarShapes, shape) || (color != BotAvatarDefaultColor && !slices.Contains(botAvatarColors, color)) {
		return "", "", false
	}
	return shape, color, true
}

// ValidBotAvatar reports whether avatar is a recognized Runeglow Flat ID or a
// legacy portrait ID accepted by internal/protocol.
func ValidBotAvatar(avatar string) bool {
	if _, _, ok := ParseBotAvatar(avatar); ok {
		return true
	}
	return protocol.ValidBotAvatar(avatar)
}

// BotAvatarFor maps seed deterministically to a protocol-valid Runeglow bot avatar ID.
func BotAvatarFor(seed string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	v := h.Sum32()
	shape := protocolBotAvatarShapes[int(v)%len(protocolBotAvatarShapes)]
	color := botAvatarColors[int(v/uint32(len(protocolBotAvatarShapes)))%len(botAvatarColors)]
	return BotAvatarPrefix + shape + "-" + color
}

// BotMotion selects how a Runeglow Flat bot avatar animates.
type BotMotion uint8

const (
	BotStill BotMotion = iota
	BotIdle
	BotUnread
	BotWorking
	BotSleeping
)

func resolveBotAvatarSpec(avatar string) (shape, color string, seed uint32) {
	if s, c, ok := ParseBotAvatar(avatar); ok {
		if c == BotAvatarDefaultColor {
			c = ""
		}
		return s, c, hashAvatarSeed(avatar)
	}
	// Legacy portrait IDs or arbitrary seeds map deterministically to a Runeglow Flat avatar.
	fallback := BotAvatarFor(avatar)
	s, c, _ := ParseBotAvatar(fallback)
	if c == BotAvatarDefaultColor {
		c = ""
	}
	return s, c, hashAvatarSeed(avatar)
}

type botMotionKey struct{}

// WithBotMotion overrides the default BotMotion used by BotAvatar and
// SquadAvatar while fn runs (for example BotWorking on an active reply avatar).
func WithBotMotion(c *ui.Context, motion BotMotion, fn func()) {
	if c == nil {
		fn()
		return
	}
	slot := ui.Local(c.Root(), botMotionKey{}, func() BotMotion { return BotIdle })
	prev := *slot
	*slot = motion
	defer func() { *slot = prev }()
	fn()
}

// BotMotionOf returns the active default BotMotion for c (BotIdle by default).
func BotMotionOf(c *ui.Context) BotMotion {
	if c == nil {
		return BotIdle
	}
	if slot := ui.Local(c.Root(), botMotionKey{}, func() BotMotion { return BotIdle }); slot != nil {
		return *slot
	}
	return BotIdle
}

// BotAvatar draws a dynamic Runeglow Flat bot avatar using the active default motion.
func BotAvatar(c *ui.Context, avatar string, size float32) ui.Element {
	return BotAvatarMoving(c, avatar, size, BotMotionOf(c))
}

// BotAvatarMoving draws a Runeglow Flat bot avatar with the requested motion state.
func BotAvatarMoving(c *ui.Context, avatar string, size float32, motion BotMotion) ui.Element {
	if !ValidBotAvatar(avatar) {
		if old, ok := Avatar(c, avatar, size); ok {
			return old
		}
	}
	shape, color, seed := resolveBotAvatarSpec(avatar)
	opts := BotAvatarOptions{
		Shape: shape,
		Color: color,
		Size:  size,
		Seed:  seed,
	}
	switch motion {
	case BotStill:
		opts.State = BotStateDefault
		opts.Paused = true
	case BotUnread:
		opts.State = BotStateUnread
	case BotWorking:
		opts.State = BotStateWorking
	case BotSleeping:
		opts.State = BotStateSleeping
	default:
		opts.State = BotStateDefault
	}
	return BotAvatarCustom(c, opts)
}

// BotAvatarRadius is the corner radius of an avatar frame drawn at size.
func BotAvatarRadius(size float32) float32 { return size / 2 }

// DrawBotAvatar paints a static Runeglow Flat bot avatar directly into r.
func DrawBotAvatar(pt *ui.Painter, r ui.Rect, avatar string) {
	if pt == nil || r.W <= 0 || r.H <= 0 {
		return
	}
	shape, colorSpec, _ := resolveBotAvatarSpec(avatar)
	preset, ok := runeglowPresets[shape]
	if !ok {
		shape = "clover"
		preset = runeglowPresets[shape]
	}
	bodyColor := resolveRuneglowColor(shape, colorSpec)
	ink := runeglowAutoInk(bodyColor)
	var sim botSim
	drawRuneglowFlat(pt, r, &sim, restBotPose(BotStateDefault), shape, bodyColor, ink, preset.Face, 0.65, 0.35)
}

// DrawSquadAvatar paints a static Runeglow Flat squad avatar cluster directly into r.
func DrawSquadAvatar(pt *ui.Painter, r ui.Rect, id string, members []string) {
	if pt == nil || r.W <= 0 || r.H <= 0 {
		return
	}
	switch len(members) {
	case 0:
		DrawBotAvatar(pt, r, BotAvatarFor(id))
		return
	case 1:
		DrawBotAvatar(pt, r, members[0])
		return
	}
	size := min(r.W, r.H)
	originX := r.X + (r.W-size)/2
	originY := r.Y + (r.H-size)/2
	member := size * 0.56
	offset := size - member
	at := [3]ui.Point{{X: 0, Y: 0}, {X: offset, Y: offset}}
	if len(members) > 2 {
		at = [3]ui.Point{{X: 0, Y: 0}, {X: offset, Y: 0}, {X: offset / 2, Y: offset}}
	}
	for i, a := range members[:min(len(members), 3)] {
		DrawBotAvatar(pt, ui.Rect{
			X: originX + at[i].X,
			Y: originY + at[i].Y,
			W: member,
			H: member,
		}, a)
	}
}
