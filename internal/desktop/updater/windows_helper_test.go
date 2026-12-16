package updater

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
)

func TestVerifyWindowsHelper(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "update.zip")
	bundle := core.WindowsInstallDirName
	helperPayload := []byte("signed helper binary")

	writeZip := func(path string, includeHelper bool) {
		t.Helper()
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(file)
		if includeHelper {
			w, err := zw.Create(bundle + "/" + windowsHelper)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(helperPayload); err != nil {
				t.Fatal(err)
			}
		} else {
			w, err := zw.Create(bundle + "/build.json")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(`{}`)); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}

	writeZip(archive, true)
	helper := filepath.Join(root, windowsHelper)
	if err := os.WriteFile(helper, helperPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyWindowsHelper(archive, bundle, helper); err != nil {
		t.Fatalf("verifyWindowsHelper = %v", err)
	}
	if err := os.WriteFile(helper, []byte("modified helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyWindowsHelper(archive, bundle, helper); err == nil || asFailure(err).Key != "updates_digest_invalid" {
		t.Fatalf("accepted a changed Windows update helper: %v", err)
	}

	missing := filepath.Join(root, "missing-helper.zip")
	writeZip(missing, false)
	if err := os.WriteFile(helper, helperPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyWindowsHelper(missing, bundle, helper); err == nil || asFailure(err).Key != "updates_package_invalid" {
		t.Fatalf("accepted an archive without Windows update helper: %v", err)
	}
}
