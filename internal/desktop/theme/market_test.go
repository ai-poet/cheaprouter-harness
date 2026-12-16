package theme

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func multiAssetFixture(t *testing.T, id, version string, assetCount int) Snapshot {
	t.Helper()
	manifest, _ := themeFixture(t)
	manifest["id"], manifest["package_version"] = id, version

	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	pngBytes := encoded.Bytes()

	assetPaths := make([]string, assetCount)
	files := map[string][]byte{}
	for i := range assetCount {
		name := "assets/slot-" + string(rune('a'+i)) + ".png"
		assetPaths[i] = name
		files[name] = append([]byte(nil), pngBytes...)
	}

	lightAssets := manifest["light"].(map[string]any)["assets"].(map[string]any)
	idx := 0
	for slot := range lightAssets {
		lightAssets[slot].(map[string]any)["path"] = assetPaths[idx%assetCount]
		idx++
	}
	darkAssets := manifest["dark"].(map[string]any)["assets"].(map[string]any)
	for slot := range darkAssets {
		darkAssets[slot].(map[string]any)["path"] = assetPaths[0]
	}

	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	files["theme.json"] = data
	snapshot, err := snapshotFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func catalogEntryForSnapshot(snapshot Snapshot, id, version string, includeAssets bool) CatalogEntry {
	entry := CatalogEntry{
		ID:      id,
		Path:    id,
		Name:    strings.ToUpper(id[:1]) + id[1:],
		Version: version,
		Author:  "Fixture",
		License: "CC0-1.0",
		Digest:  snapshot.Digest,
		Modes:   []string{"light", "dark"},
	}
	for _, name := range resourceNames(snapshot.Package) {
		if !includeAssets && name != "theme.json" {
			continue
		}
		sum := sha256.Sum256(snapshot.Files[name])
		entry.Resources = append(entry.Resources, CatalogResource{
			Path:   name,
			Bytes:  len(snapshot.Files[name]),
			Digest: "sha256:" + hex.EncodeToString(sum[:]),
		})
	}
	return entry
}

func TestMarketCacheFileNameAndIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	profile := NewProfile(t.TempDir())

	defaultMarket := NewMarket(profile)
	if got := defaultMarket.cacheFileName(); got != "catalog.json" {
		t.Fatalf("default cacheFileName = %q, want catalog.json", got)
	}
	emptyMarket := &Market{Profile: profile, CatalogURL: "   "}
	if got := emptyMarket.cacheFileName(); got != "catalog.json" {
		t.Fatalf("empty cacheFileName = %q, want catalog.json", got)
	}

	coast := profileFixture(t, "coast", "0.1.0")
	forest := profileFixture(t, "forest", "0.1.0")
	commitA := strings.Repeat("a", 40)
	commitB := strings.Repeat("b", 40)
	listingA := CatalogListing{Version: 1, Commit: commitA, Themes: []CatalogEntry{catalogEntryForSnapshot(coast, "coast", "0.1.0", true)}}
	listingB := CatalogListing{Version: 1, Commit: commitB, Themes: []CatalogEntry{catalogEntryForSnapshot(forest, "forest", "0.1.0", true)}}

	var down atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/a/catalog.json":
			_ = json.NewEncoder(w).Encode(listingA)
		case "/b/catalog.json":
			_ = json.NewEncoder(w).Encode(listingB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	marketA := NewMarket(profile)
	marketA.Client, marketA.CatalogURL = server.Client(), server.URL+"/a/catalog.json"
	marketB := NewMarket(profile)
	marketB.Client, marketB.CatalogURL = server.Client(), server.URL+"/b/catalog.json"

	nameA, nameB := marketA.cacheFileName(), marketB.cacheFileName()
	if nameA == "catalog.json" || nameB == "catalog.json" || nameA == nameB {
		t.Fatalf("custom cacheFileNames did not isolate: a=%q b=%q", nameA, nameB)
	}
	if !strings.HasPrefix(nameA, "catalog-") || !strings.HasSuffix(nameA, ".json") {
		t.Fatalf("unexpected hashed cacheFileName: %q", nameA)
	}

	if _, err := marketA.List(ctx, true); err != nil {
		t.Fatalf("marketA.List: %v", err)
	}
	if _, err := marketB.List(ctx, true); err != nil {
		t.Fatalf("marketB.List: %v", err)
	}
	for _, name := range []string{nameA, nameB} {
		if _, err := os.Stat(filepath.Join(profile.Root, ".market", name)); err != nil {
			t.Fatalf("expected cache file %q: %v", name, err)
		}
	}

	// Take the server down and restore from fresh Market instances sharing the profile.
	down.Store(true)
	freshA := NewMarket(profile)
	freshA.Client, freshA.CatalogURL = server.Client(), server.URL+"/a/catalog.json"
	gotA, err := freshA.List(ctx, true)
	if err != nil || !gotA.Unavailable || gotA.Selection("coast") == nil || gotA.Selection("forest") != nil {
		t.Fatalf("freshA restore = %+v, %v", gotA, err)
	}

	freshB := NewMarket(profile)
	freshB.Client, freshB.CatalogURL = server.Client(), server.URL+"/b/catalog.json"
	gotB, err := freshB.List(ctx, true)
	if err != nil || !gotB.Unavailable || gotB.Selection("forest") == nil || gotB.Selection("coast") != nil {
		t.Fatalf("freshB restore = %+v, %v", gotB, err)
	}
}

func TestMarketDownloadEmptyRawURL(t *testing.T) {
	t.Parallel()
	snapshot := profileFixture(t, "coast", "0.1.0")
	commit := strings.Repeat("a", 40)
	selection := ThemeSelection{
		Commit: commit,
		Entry:  catalogEntryForSnapshot(snapshot, "coast", "0.1.0", true),
	}
	market := NewMarket(NewProfile(t.TempDir()))
	market.RawURL = "   "
	if _, err := market.Download(context.Background(), selection); err == nil || !strings.Contains(err.Error(), "theme source raw URL is not configured") {
		t.Fatalf("empty RawURL error = %v, want raw URL not configured", err)
	}
}

func TestMarketConcurrentDownload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snapshot := multiAssetFixture(t, "coast", "0.1.0", 6)
	commit := strings.Repeat("c", 40)
	selection := ThemeSelection{
		Commit: commit,
		Entry:  catalogEntryForSnapshot(snapshot, "coast", "0.1.0", true),
	}

	var inFlight, maxInFlight atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "/raw/" + commit + "/coast/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, prefix)
		data, ok := snapshot.Files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if name != "theme.json" {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			inFlight.Add(-1)
		}
		_, _ = w.Write(data)
	}))
	defer server.Close()

	market := NewMarket(NewProfile(t.TempDir()))
	market.Client = server.Client()
	market.CatalogURL = server.URL + "/custom/catalog.json"
	market.RawURL = server.URL + "/raw/"

	got, err := market.Download(ctx, selection)
	if err != nil {
		t.Fatalf("concurrent Download: %v", err)
	}
	if got.Digest != snapshot.Digest {
		t.Fatalf("digest = %s, want %s", got.Digest, snapshot.Digest)
	}
	if peak := maxInFlight.Load(); peak < 2 || peak > 4 {
		t.Fatalf("peak concurrent downloads = %d, want in [2, 4]", peak)
	}
	var src map[string]any
	if err := json.Unmarshal(got.Files[themeSourceFile], &src); err != nil {
		t.Fatalf("unmarshal source metadata: %v", err)
	}
	if src["repository"] != market.CatalogURL {
		t.Fatalf("source repository = %v, want %q", src["repository"], market.CatalogURL)
	}

	// Default CatalogURL records the default repository metadata.
	market.CatalogURL = ThemeCatalogURL
	gotDefault, err := market.Download(ctx, selection)
	if err != nil {
		t.Fatalf("default catalog Download: %v", err)
	}
	var defaultSrc map[string]any
	if err := json.Unmarshal(gotDefault.Files[themeSourceFile], &defaultSrc); err != nil {
		t.Fatalf("unmarshal default source metadata: %v", err)
	}
	if defaultSrc["repository"] != "https://github.com/sailry/sailry-themes" {
		t.Fatalf("default source repository = %v", defaultSrc["repository"])
	}
}

func TestMarketConcurrentDownloadFailureAndPackageLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	snapshot := multiAssetFixture(t, "coast", "0.1.0", 5)
	commit := strings.Repeat("d", 40)

	t.Run("failure propagation", func(t *testing.T) {
		selection := ThemeSelection{
			Commit: commit,
			Entry:  catalogEntryForSnapshot(snapshot, "coast", "0.1.0", true),
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			prefix := "/raw/" + commit + "/coast/"
			name := strings.TrimPrefix(r.URL.Path, prefix)
			if name == "assets/slot-c.png" {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			data, ok := snapshot.Files[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		}))
		defer server.Close()

		market := NewMarket(NewProfile(t.TempDir()))
		market.Client = server.Client()
		market.RawURL = server.URL + "/raw/"
		if _, err := market.Download(ctx, selection); err == nil {
			t.Fatal("Download succeeded despite failing asset")
		}
	})

	t.Run("package byte limit", func(t *testing.T) {
		// Include only theme.json in entry.Resources so entry.validate passes
		// while the 5 downloaded assets each stay under themeFileLimit (8 MiB)
		// but together exceed themePackageLimit (32 MiB).
		selection := ThemeSelection{
			Commit: commit,
			Entry:  catalogEntryForSnapshot(snapshot, "coast", "0.1.0", false),
		}
		largeAsset := make([]byte, 7*1024*1024)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			prefix := "/raw/" + commit + "/coast/"
			name := strings.TrimPrefix(r.URL.Path, prefix)
			if name == "theme.json" {
				_, _ = w.Write(snapshot.Files[name])
				return
			}
			_, _ = w.Write(largeAsset)
		}))
		defer server.Close()

		market := NewMarket(NewProfile(t.TempDir()))
		market.Client = server.Client()
		market.RawURL = server.URL + "/raw/"
		if _, err := market.Download(ctx, selection); err == nil || !strings.Contains(err.Error(), "theme resource exceeds its byte limit") {
			t.Fatalf("oversized package error = %v, want byte limit error", err)
		}
	})
}
