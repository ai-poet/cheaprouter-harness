package node

import (
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func projectRootPaths(t *testing.T) (root, outside string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, outside = filepath.Join(base, "projects"), filepath.Join(base, "projects-other")
	for _, dir := range []string{root, outside} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return root, outside
}

func requireProjectPathFault(t *testing.T, err error, want protocol.ErrorCode) {
	t.Helper()
	var fault *protocol.Fault
	if !errors.As(err, &fault) || fault.Code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestProjectRootBoundsAdmissionAndBrowse(t *testing.T) {
	root, outside := projectRootPaths(t)
	child := filepath.Join(root, "sample")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	n := &Node{projectRoot: root}
	registration := func(path string) protocol.Command {
		return protocol.Command{Kind: "register_project", Data: &protocol.CommandRegisterProjectPayload{Name: "Sample", Path: path}}
	}
	browse := func(node *Node, path *string) (protocol.Output, error) {
		return node.inspectWorkspaceFiles(t.Context(), protocol.Request{Command: protocol.Command{
			Kind: "browse_files", Data: &protocol.CommandBrowseFilesPayload{Directory: path},
		}}, "", core.ManualFiles, nil)
	}
	if prepared, err := n.prepare(t.Context(), registration(child)); err != nil || prepared.Path != child {
		t.Fatalf("register inside root = %+v, %v", prepared, err)
	}
	if prepared, err := (&Node{}).prepare(t.Context(), registration(outside)); err != nil || prepared.Path != outside {
		t.Fatalf("register outside with no boundary = %+v, %v", prepared, err)
	}
	if _, err := browse(&Node{}, &outside); err != nil {
		t.Fatalf("browse outside with no boundary: %v", err)
	}
	_, err := n.prepare(t.Context(), registration(outside))
	requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
	_, err = browse(n, nil)
	requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
	_, err = browse(n, &outside)
	requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
	out, err := browse(n, &root)
	if err != nil {
		t.Fatal(err)
	}
	listing := out.Data.(protocol.FileBrowserListing)
	if listing.Parent != nil || len(listing.Locations) != 0 || listing.Directory.Path != root {
		t.Fatalf("bounded browser listing = %+v", listing)
	}
	for _, path := range []string{"../projects-other", "%2e%2e%2fprojects-other"} {
		_, err := n.prepare(t.Context(), registration(path))
		requireProjectPathFault(t, err, protocol.ErrorCodeInvalidRequest)
		_, err = browse(n, &path)
		requireProjectPathFault(t, err, protocol.ErrorCodeInvalidRequest)
	}
	t.Run("symlink escapes", func(t *testing.T) {
		if err := os.Remove(child); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, child); err != nil {
			t.Skip("symbolic links unavailable:", err)
		}
		_, err := browse(n, &child)
		requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
		_, err = n.prepare(t.Context(), protocol.Command{
			Kind: "update_project", Data: &protocol.CommandUpdateProjectPayload{
				Name: "Sample", Path: child, Appearance: protocol.DefaultProjectsAppearance(),
				Expected: protocol.Project{Name: "Sample", Path: child},
			},
		})
		requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
		_, err = n.prepare(t.Context(), protocol.Command{
			Kind: "register_worktree", Data: &protocol.CommandRegisterWorktreePayload{Path: child},
		})
		requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
	})
}

func TestProjectRootBoundsFilePaths(t *testing.T) {
	root, outside := projectRootPaths(t)
	node := &Node{projectRoot: root}
	path := filepath.Join(outside, "new")
	cmd := protocol.Command{Kind: "manage_files", Data: &protocol.FileBrowserAction{
		Kind: "create_directory", Data: &protocol.FileBrowserActionCreateDirectoryPayload{Path: path},
	}}
	requireProjectPathFault(t, node.protectWorkspaceMutation("", "", cmd, nil, externalFileScope{}), protocol.ErrorCodePermissionDenied)
	_, err := node.externalFilePath(root, path)
	requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
	if got, err := (&Node{}).externalFilePath(root, path); err != nil || got != path {
		t.Fatalf("absolute external path with no boundary = %q, %v", got, err)
	}
	target := filepath.Join(root, "new", "file")
	if got, err := node.boundedProjectFile(target); err != nil || got != target {
		t.Fatalf("new target inside project root = %q, %v", got, err)
	}
	if got, err := node.externalFilePath(filepath.Join(root, "worktree"), target); err != nil || got != target {
		t.Fatalf("absolute path outside worktree but inside ProjectRoot = %q, %v", got, err)
	}
	t.Run("linked ancestor", func(t *testing.T) {
		link := filepath.Join(root, "link")
		if err := os.Symlink(outside, link); err != nil {
			t.Skip("symbolic links unavailable:", err)
		}
		_, err := node.externalFilePath(root, filepath.Join(link, "missing", "file"))
		requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
	})
}

func TestProjectRootBoundsMediaInputPaths(t *testing.T) {
	root, outside := projectRootPaths(t)
	node := &Node{projectRoot: root}
	project := protocol.NewProjectID()
	for _, dir := range []string{root, outside} {
		f, err := os.Create(filepath.Join(dir, "image.png"))
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(png.Encode(f, image.NewRGBA(image.Rect(0, 0, 1, 1))), f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	inv := &store.AgentInvocation{Worktree: protocol.Worktree{Project: &project, Path: outside}}
	_, err := node.loadReferenceImages(t.Context(), inv, []string{"image.png"})
	requireProjectPathFault(t, err, protocol.ErrorCodePermissionDenied)
	if refs, err := (&Node{}).loadReferenceImages(t.Context(), inv, []string{"image.png"}); err != nil || len(refs) != 1 {
		t.Fatalf("load outside image with no boundary: %v", err)
	}
	inv.Worktree.Path = filepath.Join(root, "sample")
	if err := os.Mkdir(inv.Worktree.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../image.png", "%2e%2e%2fimage.png", "%2e%2e/image.png"} {
		_, err := node.loadReferenceImages(t.Context(), inv, []string{name})
		if err == nil {
			t.Errorf("opened reference image %q outside the worktree", name)
		}
	}
	t.Run("linked source", func(t *testing.T) {
		if err := os.Symlink(filepath.Join(outside, "image.png"), filepath.Join(inv.Worktree.Path, "linked.png")); err != nil {
			t.Skip("symbolic links unavailable:", err)
		}
		if _, err := node.loadReferenceImages(t.Context(), inv, []string{"linked.png"}); err == nil {
			t.Fatal("opened a media source linked outside the project root")
		}
	})
}

func TestProjectRootRejectsInvalidStartupPath(t *testing.T) {
	n, err := StartWithOptions(t.Context(), t.TempDir(), Options{ProjectRoot: "relative"})
	if n != nil {
		_ = n.Stop(context.Background())
	}
	requireProjectPathFault(t, err, protocol.ErrorCodeInvalidRequest)
}

func TestProjectRootBoundsStoredWorkspace(t *testing.T) {
	root, outside := projectRootPaths(t)
	workspace := filepath.Join(root, "worktree")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	node, err := StartWithOptions(ctx, filepath.Join(t.TempDir(), "profile"), Options{ProjectRoot: root, MCP: fixtureMCPOptions()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := node.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	project := commandFixture(t, node, protocol.Command{Kind: "register_project",
		Data: &protocol.CommandRegisterProjectPayload{Name: "Sample", Path: workspace},
	}).Data.(protocol.Project)
	var worktree protocol.WorktreeID
	for _, tree := range snapshotFixture(t, node).Worktrees {
		if tree.Project != nil && *tree.Project == project.ID && tree.Main {
			worktree = tree.ID
		}
	}
	read := protocol.Command{Kind: "list_directory", Data: &protocol.CommandListDirectoryPayload{Worktree: worktree}}
	commandFixture(t, node, read)
	if err := os.Remove(workspace); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, workspace); err != nil {
		t.Skip("symbolic links unavailable:", err)
	}
	response := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), read))
	if response.Fault == nil || response.Fault.Code != protocol.ErrorCodePermissionDenied {
		t.Fatalf("read after a worktree was replaced by an outside link = %+v", response)
	}
}
