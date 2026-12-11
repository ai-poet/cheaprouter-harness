package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestStorageCleanupReclaimsProfileSpace(t *testing.T) {
	t.Parallel()
	profile := filepath.Join(t.TempDir(), "profile")
	node, err := startFixtureNode(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })
	resolved := node.profile.Ownership.Path

	upgradeDir := filepath.Join(resolved, "storage", "backups", "node-before-upgrade-fixture")
	if err := os.MkdirAll(upgradeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upgradeDir, "node.turso"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}

	logDir := filepath.Join(resolved, "logs", "desktop")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rotatedLog := filepath.Join(logDir, "current-2026-01-01T00-00-00.000.log.gz")
	activeLog := filepath.Join(logDir, "current.log")
	lockFile := filepath.Join(logDir, "writer.lock")
	if err := os.WriteFile(rotatedLog, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activeLog, []byte("active\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tmpDir := filepath.Join(resolved, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleFile := filepath.Join(tmpDir, "stale.tmp")
	freshFile := filepath.Join(tmpDir, "fresh.tmp")
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "protected.txt")
	if err := os.WriteFile(outsideFile, []byte("keep-outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapedLink := filepath.Join(tmpDir, "escape.tmp")
	_ = os.Symlink(outsideFile, escapedLink)

	if err := os.WriteFile(staleFile, make([]byte, 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(staleFile, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	out := commandFixture(t, node, protocol.Command{Kind: "clean_storage"})
	result, ok := out.Data.(protocol.StorageCleanupResult)
	if !ok {
		t.Fatalf("clean_storage output = %T, want StorageCleanupResult", out.Data)
	}
	if !result.Compacted {
		t.Fatalf("Compacted = false, want true")
	}
	if result.RemovedUpgradeBackups != 1 {
		t.Fatalf("RemovedUpgradeBackups = %d, want 1", result.RemovedUpgradeBackups)
	}
	if result.RemovedLogs != 1 {
		t.Fatalf("RemovedLogs = %d, want 1", result.RemovedLogs)
	}
	if result.RemovedCacheFiles != 1 {
		t.Fatalf("RemovedCacheFiles = %d, want 1", result.RemovedCacheFiles)
	}
	if result.ReclaimedBytes < 8192+2048+1024 {
		t.Fatalf("ReclaimedBytes = %d, want >= %d", result.ReclaimedBytes, 8192+2048+1024)
	}

	if _, err := os.Stat(upgradeDir); !os.IsNotExist(err) {
		t.Fatalf("upgrade backup was not removed: %v", err)
	}
	if _, err := os.Stat(rotatedLog); !os.IsNotExist(err) {
		t.Fatalf("rotated log was not removed: %v", err)
	}
	if _, err := os.Stat(activeLog); err != nil {
		t.Fatalf("active log was removed: %v", err)
	}
	if _, err := os.Stat(lockFile); err != nil {
		t.Fatalf("writer.lock was removed: %v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("stale tmp file was not removed: %v", err)
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Fatalf("fresh tmp file was removed: %v", err)
	}
	if body, err := os.ReadFile(outsideFile); err != nil || string(body) != "keep-outside" {
		t.Fatalf("outside symlink target was modified: %q, %v", body, err)
	}
}
