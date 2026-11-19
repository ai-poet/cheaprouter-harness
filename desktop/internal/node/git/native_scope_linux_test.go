package git

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxGitScope(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(home, "profile")
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
		want bool
	}{
		{"workspace", filepath.Join(home, "workspace"), true},
		{"profile sibling", filepath.Join(home, "profile-copy"), true},
		{"home", home, false},
		{"home ancestor", filepath.Dir(home), false},
		{"configuration", filepath.Join(home, ".config", "work"), false},
		{"private keys", filepath.Join(home, ".ssh"), false},
		{"profile", profile, false},
		{"profile data", filepath.Join(profile, "data"), false},
		{"system directory", "/etc/git", false},
		{"relative directory", "workspace", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if allowed := gitScopeAllowed(tc.path, home, profile); allowed != tc.want {
				t.Fatalf("gitScopeAllowed(%q) = %t, want %t", tc.path, allowed, tc.want)
			}
		})
	}
}
