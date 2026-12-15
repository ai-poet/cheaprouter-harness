package node

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func (node *Node) prepare(ctx context.Context, command protocol.Command) (store.PreparedPaths, error) {
	if draft, ok := command.Data.(*protocol.ProjectsDraft); ok && command.Kind == "create_project" && draft.Source.Kind == "clone" {
		if node.projectRoot != "" {
			return store.PreparedPaths{}, &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "only local project registration is allowed with a project root"}
		}
		if err := store.ValidateProjectDraft(*draft); err != nil {
			return store.PreparedPaths{}, err
		}
		source := draft.Source.Data.(*protocol.ProjectsSourceClonePayload)
		canonical, err := node.git.Clone(ctx, source.Url, draft.Path, source.Branch)
		return store.PreparedPaths{Path: canonical}, err
	}
	prepared, err := store.PreparePaths(command)
	if err != nil {
		return prepared, err
	}
	if prepared.Path != "" && node.projectRoot != "" {
		// Also check an unchanged path: it may now point at a different directory.
		prepared.Path, err = node.boundedProjectPath(prepared.Path)
		if err != nil {
			return prepared, err
		}
	}
	var project protocol.ProjectID
	switch input := command.Data.(type) {
	case *protocol.CommandRegisterWorktreePayload:
		project = input.Project
	case *protocol.CommandUpdateProjectPayload:
		if prepared.Path == input.Expected.Path {
			return prepared, nil
		}
		project = input.Expected.ID
	default:
		return prepared, nil
	}
	var root string
	var trees []protocol.Worktree
	err = node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		if err := db.QueryRowContext(ctx, "SELECT path FROM projects WHERE id=?1", project.String()).Scan(&root); err != nil {
			return err
		}
		if command.Kind == "register_worktree" {
			return nil
		}
		var err error
		trees, err = store.ReadWorktrees(ctx, db)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return prepared, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "project does not exist on this Node"}
	}
	if err != nil {
		return prepared, err
	}
	if command.Kind == "register_worktree" {
		if err := node.verifyRegisteredDirectory(root); err != nil {
			return prepared, err
		}
		if root == prepared.Path {
			return prepared, verifyGitMembership(ctx, root, prepared.Path)
		}
		prepared.Checkout, err = node.captureCheckout(ctx, root, prepared.Path)
		return prepared, err
	}
	for _, tree := range trees {
		if tree.Project != nil && *tree.Project == project && !tree.Main {
			path, err := node.boundedProjectPath(tree.Path)
			if err != nil {
				return prepared, err
			}
			if err := verifyGitMembership(ctx, prepared.Path, path); err != nil {
				return prepared, err
			}
		}
	}
	return prepared, nil
}

func projectPathDenied() *protocol.Fault {
	return &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "path is outside the project root"}
}

func (node *Node) boundedProjectPath(path string) (string, error) {
	if node.projectRoot == "" {
		return path, nil
	}
	canonical, err := store.WorkspaceDirectory(path)
	if err != nil {
		return "", err
	}
	if !withinWorkspace(canonical, node.projectRoot) {
		return "", projectPathDenied()
	}
	return canonical, nil
}

// Registered paths are already canonical. Following a replacement link
// would transfer the registration to a different directory, even in bounds.
func (node *Node) verifyRegisteredDirectory(path string) error {
	canonical, err := store.WorkspaceDirectory(path)
	if err != nil {
		return err
	}
	if node.projectRoot != "" && !withinWorkspace(canonical, node.projectRoot) {
		return projectPathDenied()
	}
	if canonical != path {
		return &protocol.Fault{Code: protocol.ErrorCodeConflict, Message: "registered directory was redirected"}
	}
	return nil
}

// boundedProjectFile resolves existing links, including links in ancestors of
// a new target. Broken links are not treated as missing files.
func (node *Node) boundedProjectFile(path string) (string, error) {
	if node.projectRoot == "" {
		return path, nil
	}
	if !filepath.IsAbs(path) {
		return "", projectPathDenied()
	}
	current, missing := filepath.Clean(path), ""
	for {
		canonical, err := filepath.EvalSymlinks(current)
		if err == nil {
			canonical = filepath.Join(canonical, missing)
			if !withinWorkspace(canonical, node.projectRoot) {
				return "", projectPathDenied()
			}
			return canonical, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", projectPathDenied()
		}
		if _, err := os.Lstat(current); !errors.Is(err, os.ErrNotExist) {
			return "", projectPathDenied()
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", projectPathDenied()
		}
		missing = filepath.Join(filepath.Base(current), missing)
		current = parent
	}
}

// go-git opens linked worktrees; retained roots reject replaced acquisition paths.
func verifyGitMembership(ctx context.Context, root, destination string) error {
	if len(destination) > 4096 || strings.ContainsFunc(destination, unicode.IsControl) || !filepath.IsAbs(destination) {
		return &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "expected an absolute worktree directory"}
	}
	retained, err := core.OpenFiles(root, core.ManualFiles)
	if err != nil {
		return err
	}
	defer retained.Close()
	member, err := core.OpenFiles(destination, core.ManualFiles)
	if err != nil {
		return err
	}
	defer member.Close()
	rootBefore, err := os.Stat(root)
	if err != nil {
		return err
	}
	memberBefore, err := os.Stat(destination)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	common, err := gitCommon(root)
	if err != nil {
		return err
	}
	other, err := gitCommon(destination)
	if err != nil {
		return err
	}
	if common != other {
		return &protocol.Fault{Code: protocol.ErrorCodeConflict, Message: "worktree belongs to a different Git repository"}
	}
	for _, entry := range []struct {
		path   string
		before os.FileInfo
	}{{root, rootBefore}, {destination, memberBefore}} {
		current, err := core.OpenFiles(entry.path, core.ManualFiles)
		if err != nil {
			return err
		}
		_ = current.Close()
		after, err := os.Stat(entry.path)
		if err != nil {
			return err
		}
		if !os.SameFile(entry.before, after) {
			return &protocol.Fault{Code: protocol.ErrorCodeConflict, Message: "worktree directory changed during inspection"}
		}
	}
	return nil
}

const maxGitMetadataFileBytes = 8192

func readBoundedGitFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxGitMetadataFileBytes+1))
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return "", err
	}
	if len(data) > maxGitMetadataFileBytes {
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	text := strings.TrimRight(string(data), "\r\n")
	if strings.ContainsFunc(text, unicode.IsControl) {
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	return strings.TrimSpace(text), nil
}

func resolveGitDir(root string) (string, error) {
	dotGit := filepath.Join(root, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	var gitDir string
	switch {
	case info.IsDir():
		gitDir = dotGit
	case info.Mode().IsRegular():
		line, err := readBoundedGitFile(dotGit)
		if err != nil {
			return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
		}
		rest, ok := strings.CutPrefix(line, "gitdir:")
		if !ok {
			return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
		}
		target := strings.TrimSpace(rest)
		if target == "" {
			return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, target)
		}
		gitDir = filepath.Clean(target)
	default:
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	headInfo, err := os.Stat(filepath.Join(gitDir, "HEAD"))
	if err != nil || headInfo.IsDir() {
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	return gitDir, nil
}

func gitCommon(root string) (string, error) {
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return "", err
	}
	resolvedGitDir, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	common := resolvedGitDir
	commonFile := filepath.Join(resolvedGitDir, "commondir")
	if _, err := os.Lstat(commonFile); err == nil {
		target, err := readBoundedGitFile(commonFile)
		if err != nil || target == "" {
			return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
		}
		if filepath.IsAbs(target) {
			common = filepath.Clean(target)
		} else {
			common = filepath.Clean(filepath.Join(resolvedGitDir, target))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	resolved, err := filepath.EvalSymlinks(common)
	if err != nil {
		return "", &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "Git repository is unavailable"}
	}
	return resolved, nil
}
