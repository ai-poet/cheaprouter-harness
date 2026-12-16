package theme

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/egoist/mygo/ui"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	customBackgroundMaxBytes     = 16 << 20
	customBackgroundMaxPixels    = 64 << 20
	customBackgroundMaxEdge      = 2560
	customBackgroundMaxInputEdge = 16384
)

// CustomBackground configures an optional user-supplied window background image.
type CustomBackground struct {
	File    string  // basename inside profile's backgrounds/ dir; empty disables custom background
	AutoDim bool    // automatically dim the background in dark mode
	Dim     float32 // dark-mode scrim strength, 0..0.85
	Opacity float32 // image opacity, 0.10..1.0
}

// DefaultCustomBackground enables dark-mode auto-dimming at 50% with full image opacity.
var DefaultCustomBackground = CustomBackground{
	AutoDim: true,
	Dim:     0.50,
	Opacity: 1.0,
}

// Normalized clamps Dim and Opacity to valid bounds.
func (b CustomBackground) Normalized() CustomBackground {
	if b.Dim < 0 {
		b.Dim = 0
	} else if b.Dim > 0.85 {
		b.Dim = 0.85
	}
	if b.Opacity <= 0 {
		b.Opacity = 1.0
	} else if b.Opacity < 0.10 {
		b.Opacity = 0.10
	} else if b.Opacity > 1.0 {
		b.Opacity = 1.0
	}
	return b
}

// ValidCustomBackgroundFile reports whether name is a safe managed background filename.
func ValidCustomBackgroundFile(name string) bool {
	if name == "" || len(name) > 128 || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".webp":
		return true
	default:
		return false
	}
}

// managedBackgroundName matches the files ImportCustomBackground creates:
// custom-<12 lowercase hex>.<png|jpg|jpeg|webp>. Cleanup removes only these,
// never other user files that happen to share the custom- prefix.
func managedBackgroundName(name string) bool {
	if !strings.HasPrefix(name, "custom-") {
		return false
	}
	rest := strings.TrimPrefix(name, "custom-")
	dot := strings.IndexByte(rest, '.')
	if dot != 12 || !ValidCustomBackgroundFile(name) {
		return false
	}
	digest := rest[:dot]
	if digest != strings.ToLower(digest) {
		return false
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return false
	}
	switch rest[dot:] {
	case ".png", ".jpg", ".jpeg", ".webp":
		return true
	default:
		return false
	}
}

var customBgState = struct {
	mu      sync.Mutex
	dir     string // profile directory whose backgrounds/ subdirectory is managed
	file    string
	bitmap  *ui.Bitmap
	loading bool
	failed  bool
}{}

var customBgWatchers = struct {
	sync.Mutex
	next uint64
	fns  map[uint64]func()
}{fns: map[uint64]func(){}}

// OnCustomBackgroundChange registers a callback invoked after a custom
// background bitmap is loaded, imported, or cleared. The returned func
// unregisters it.
func OnCustomBackgroundChange(changed func()) func() {
	if changed == nil {
		return func() {}
	}
	customBgWatchers.Lock()
	customBgWatchers.next++
	id := customBgWatchers.next
	customBgWatchers.fns[id] = changed
	customBgWatchers.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			customBgWatchers.Lock()
			delete(customBgWatchers.fns, id)
			customBgWatchers.Unlock()
		})
	}
}

// picturesChanged notifies registered UI watchers that the decoded bitmap or
// the managed files changed, so an idle window repaints after an async load.
func picturesChanged() {
	customBgWatchers.Lock()
	fns := make([]func(), 0, len(customBgWatchers.fns))
	for _, fn := range customBgWatchers.fns {
		fns = append(fns, fn)
	}
	customBgWatchers.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// normalizeProfileDir cleans a profile path consistently for state checks.
func normalizeProfileDir(profileDir string) string {
	profileDir = strings.TrimSpace(profileDir)
	if profileDir == "" {
		return ""
	}
	return filepath.Clean(profileDir)
}

// openBackgroundRoot opens profileDir as an os.Root and verifies that its
// backgrounds/ directory is an ordinary directory, not a symlink escaping
// the profile. All managed reads, writes and removals go through this root.
func openBackgroundRoot(profileDir string, create bool) (*os.Root, error) {
	profileDir = normalizeProfileDir(profileDir)
	if profileDir == "" {
		return nil, errors.New("profile directory is required")
	}
	if create {
		if err := os.MkdirAll(profileDir, 0o700); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(profileDir)
	if err != nil {
		return nil, err
	}
	info, err := root.Lstat("backgrounds")
	if err != nil {
		if create && errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir("backgrounds", 0o700); err != nil {
				root.Close()
				return nil, err
			}
			return root, nil
		}
		root.Close()
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		root.Close()
		return nil, errors.New("backgrounds path is not an ordinary directory")
	}
	return root, nil
}

// decodeBackgroundBitmap validates image dimensions, decodes PNG/JPEG/WebP,
// downscales images whose longer edge exceeds customBackgroundMaxEdge, and
// builds a MyGo bitmap without relying on newer ui.DecodeBitmapScaled APIs.
func decodeBackgroundBitmap(data []byte) (*ui.Bitmap, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > customBackgroundMaxInputEdge || cfg.Height > customBackgroundMaxInputEdge ||
		uint64(cfg.Width)*uint64(cfg.Height) > customBackgroundMaxPixels {
		return nil, errors.New("invalid background image")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || img == nil {
		return nil, errors.New("could not decode background image")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || uint64(w)*uint64(h) > customBackgroundMaxPixels {
		return nil, errors.New("invalid background image")
	}
	if maxEdge := max(w, h); maxEdge > customBackgroundMaxEdge {
		scale := float64(customBackgroundMaxEdge) / float64(maxEdge)
		nw := max(1, int(float64(w)*scale+0.5))
		nh := max(1, int(float64(h)*scale+0.5))
		dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, b, xdraw.Over, nil)
		img = dst
	}
	bmp := ui.NewBitmap(img)
	if bmp == nil {
		return nil, errors.New("could not decode background image")
	}
	return bmp, nil
}

// SetCustomBackgroundRoot sets the desktop profile directory whose backgrounds/
// subdirectory stores managed custom background images.
func SetCustomBackgroundRoot(profileDir string) {
	dir := normalizeProfileDir(profileDir)
	customBgState.mu.Lock()
	if customBgState.dir != dir {
		customBgState.dir = dir
		customBgState.file = ""
		customBgState.bitmap = nil
		customBgState.loading = false
		customBgState.failed = false
	}
	customBgState.mu.Unlock()
}

// CustomBackgroundBitmap returns the decoded bitmap for file, loading it off the
// UI thread on first request when not yet cached.
func CustomBackgroundBitmap(file string) *ui.Bitmap {
	if !ValidCustomBackgroundFile(file) {
		return nil
	}
	customBgState.mu.Lock()
	dir := customBgState.dir
	if dir == "" {
		customBgState.mu.Unlock()
		return nil
	}
	if customBgState.file == file {
		bmp := customBgState.bitmap
		if bmp != nil || customBgState.loading || customBgState.failed {
			customBgState.mu.Unlock()
			return bmp
		}
	} else {
		customBgState.file = file
		customBgState.bitmap = nil
		customBgState.failed = false
	}
	customBgState.loading = true
	customBgState.mu.Unlock()

	go func(rootDir, name string) {
		var bmp *ui.Bitmap
		data, err := readManagedBackground(rootDir, name, customBackgroundMaxBytes)
		if err == nil {
			bmp, _ = decodeBackgroundBitmap(data)
		}
		updated := false
		customBgState.mu.Lock()
		if customBgState.dir == rootDir && customBgState.file == name {
			customBgState.bitmap = bmp
			customBgState.loading = false
			customBgState.failed = bmp == nil
			updated = true
		}
		customBgState.mu.Unlock()
		if updated {
			picturesChanged()
		}
	}(dir, file)
	return nil
}

var customBgOpMu sync.Mutex

// ImportCustomBackground validates srcPath, copies it into profileDir/backgrounds,
// warms the decoded bitmap cache, and returns the managed filename.
func ImportCustomBackground(ctx context.Context, profileDir, srcPath string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	profile := normalizeProfileDir(profileDir)
	if profile == "" {
		return "", errors.New("profile directory is required")
	}
	ext := strings.ToLower(filepath.Ext(srcPath))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp":
	default:
		return "", errors.New("unsupported background image format")
	}
	data, err := readBoundedFile(srcPath, customBackgroundMaxBytes)
	if err != nil {
		return "", err
	}
	bmp, err := decodeBackgroundBitmap(data)
	if err != nil {
		return "", err
	}
	customBgOpMu.Lock()
	defer customBgOpMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root, err := openBackgroundRoot(profile, true)
	if err != nil {
		return "", err
	}
	defer root.Close()
	sum := sha256.Sum256(data)
	name := "custom-" + hex.EncodeToString(sum[:6]) + ext
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	tmp := "backgrounds/.bg-" + hex.EncodeToString(suffix[:])
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer root.Remove(tmp)
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := root.Rename(tmp, "backgrounds/"+name); err != nil {
		return "", err
	}
	if dirFile, err := root.Open("backgrounds"); err == nil {
		if entries, err := dirFile.ReadDir(-1); err == nil {
			for _, entry := range entries {
				if entry.Name() != name && managedBackgroundName(entry.Name()) {
					_ = root.Remove("backgrounds/" + entry.Name())
				}
			}
		}
		_ = dirFile.Close()
	}
	customBgState.mu.Lock()
	customBgState.dir = profile
	customBgState.file = name
	customBgState.bitmap = bmp
	customBgState.loading = false
	customBgState.failed = false
	customBgState.mu.Unlock()
	picturesChanged()
	return name, nil
}

// ClearCustomBackground clears the cached background bitmap and removes managed
// custom background files from profileDir/backgrounds.
func ClearCustomBackground(profileDir string) {
	customBgOpMu.Lock()
	defer customBgOpMu.Unlock()
	profile := normalizeProfileDir(profileDir)
	customBgState.mu.Lock()
	if profile == "" || customBgState.dir == profile {
		customBgState.file = ""
		customBgState.bitmap = nil
		customBgState.loading = false
		customBgState.failed = false
	}
	customBgState.mu.Unlock()
	if profile != "" {
		if root, err := openBackgroundRoot(profile, false); err == nil {
			if dirFile, err := root.Open("backgrounds"); err == nil {
				entries, _ := dirFile.ReadDir(-1)
				_ = dirFile.Close()
				for _, entry := range entries {
					if managedBackgroundName(entry.Name()) {
						_ = root.Remove("backgrounds/" + entry.Name())
					}
				}
			}
			_ = root.Close()
		}
	}
	picturesChanged()
}

func readManagedBackground(profileDir, name string, limit int64) ([]byte, error) {
	if !ValidCustomBackgroundFile(name) {
		return nil, errors.New("invalid background file")
	}
	root, err := openBackgroundRoot(profileDir, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := "backgrounds/" + name
	info, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, errors.New("background image exceeds size limit")
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("background image exceeds size limit")
	}
	return data, nil
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, errors.New("background image exceeds size limit")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("background image exceeds size limit")
	}
	return data, nil
}
