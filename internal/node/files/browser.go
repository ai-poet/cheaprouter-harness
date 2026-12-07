package files

import (
	"context"
	"errors"
	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/shirou/gopsutil/v4/disk"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"unicode/utf8"
)

func Browse(ctx context.Context, directory *string, after *protocol.DirectoryCursor) (protocol.FileBrowserListing, error) {
	return browse(ctx, directory, after, nil)
}

// BrowseWithin resolves the selected directory with check before opening it;
// it exposes neither machine-wide locations nor a parent outside the boundary.
func BrowseWithin(ctx context.Context, directory string, after *protocol.DirectoryCursor, check func(string) (string, error)) (protocol.FileBrowserListing, error) {
	return browse(ctx, &directory, after, check)
}

func browse(ctx context.Context, directory *string, after *protocol.DirectoryCursor, check func(string) (string, error)) (protocol.FileBrowserListing, error) {
	out := protocol.DefaultFileBrowserListing()
	out.Separator = protocol.Char(string(filepath.Separator))
	var home, path string
	var e error
	if check == nil {
		home, e = browserHome(os.UserHomeDir, user.Current)
		if e != nil && directory == nil {
			return out, e
		}
		path = home
	}
	if directory != nil {
		path = *directory
	}
	if !filepath.IsAbs(path) || !utf8.ValidString(path) {
		return out, invalid("an absolute UTF-8 path is required")
	}
	if check != nil {
		path, e = check(path)
		if e != nil {
			return out, e
		}
	} else {
		path, e = filepath.EvalSymlinks(path)
	}
	// A directory that is not there, or that the Node may not reach, is told
	// from a Node that cannot answer.
	switch {
	case errors.Is(e, fs.ErrNotExist):
		return out, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: e.Error()}
	case errors.Is(e, fs.ErrPermission):
		return out, &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: e.Error()}
	case e != nil:
		return out, e
	}
	files, e := core.OpenFiles(path, core.ManualFiles)
	if e != nil {
		return out, e
	}
	defer files.Close()
	out.Directory, e = files.ListDirectory(ctx, "", after)
	if e != nil {
		return out, e
	}
	out.Directory.Path = path
	parent := filepath.Dir(path)
	if parent != path {
		if check == nil {
			out.Parent = &parent
		} else if bounded, err := check(parent); err == nil {
			out.Parent = &bounded
		}
	}
	if check != nil {
		return out, nil
	}
	// The places and devices go with a directory's first page.
	if after != nil {
		return out, nil
	}
	seen := map[string]bool{}
	add := func(location protocol.FileBrowserLocation) {
		if location.Path == "" || seen[location.Path] || !utf8.ValidString(location.Path) || !utf8.ValidString(location.Name) {
			return
		}
		if m, e := os.Stat(location.Path); e != nil || !m.IsDir() || !readable(location.Path) {
			return
		}
		seen[location.Path] = true
		out.Locations = append(out.Locations, location)
	}
	// The standard folders that exist, as the system places them; one set to
	// the home itself adds nothing.
	if home != "" {
		add(protocol.FileBrowserLocation{Kind: protocol.FileBrowserLocationKindHome, Path: home})
		for _, entry := range systemPlaces(home) {
			add(protocol.FileBrowserLocation{Kind: entry.kind, Path: entry.path})
		}
	}
	// The devices, and the root of the directory shown where they do not
	// hold it. Mounts that cannot be listed leave that root alone.
	if mounts, e := disk.PartitionsWithContext(ctx, false); e == nil || len(mounts) > 0 {
		account := ""
		if current, e := user.Current(); e == nil {
			account = current.Username
		}
		startup := ""
		if runtime.GOOS == "darwin" {
			startup = startupName("/Volumes")
		}
		for _, volume := range volumes(runtime.GOOS, mounts, account, startup, driveDetail) {
			add(volume)
		}
	}
	add(protocol.FileBrowserLocation{Kind: protocol.FileBrowserLocationKindRoot, Path: filepath.VolumeName(path) + string(filepath.Separator)})
	return out, nil
}

// A system service may have no HOME environment, while its OS account still
// has a home. Preserve explicit absolute homes for isolated source runs.
func browserHome(environment func() (string, error), account func() (*user.User, error)) (string, error) {
	if home, err := environment(); err == nil && filepath.IsAbs(home) && utf8.ValidString(home) {
		return home, nil
	}
	current, err := account()
	if err != nil {
		return "", err
	}
	if current == nil || !filepath.IsAbs(current.HomeDir) || !utf8.ValidString(current.HomeDir) {
		return "", invalid("the host account has no absolute UTF-8 home directory")
	}
	return current.HomeDir, nil
}
