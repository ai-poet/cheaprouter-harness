package node

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"lukechampine.com/blake3"
)

func TestWorktreeCleanupCooldown(t *testing.T) {
	var kept keptWorktrees
	first, second := protocol.NewWorktreeID(), protocol.NewWorktreeID()
	now := time.Now()
	deadline := kept.remember(first, now)
	if !kept.contains(first, now.Add(2*time.Second)) || kept.contains(second, now) {
		t.Fatal("a recent failure should defer only the same target")
	}
	kept.remember(second, deadline)
	if kept.contains(first, deadline) || !kept.contains(second, deadline) {
		t.Fatal("an expired worktree should be available for the next cleanup")
	}
}

// Over 1 s: each Node start installs and verifies the bundled packages.
func TestRemovedSessionWorkspace(t *testing.T) {
	t.Parallel()
	profile := filepath.Join(t.TempDir(), "profile")
	node, err := startFixtureNode(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = node.Stop(context.Background())
		}
	})
	private := func(node *Node, text string) (protocol.Session, string) {
		t.Helper()
		session := sessionFixture(t, node)
		commandFixture(t, node, protocol.Command{Kind: "write_file", Data: protocol.CommandWriteFilePayload{Worktree: session.Worktree, Path: "output.txt", Text: text}})
		root := core.SessionWorkspace(node.profile.Ownership.Path, session.ID)
		if body, err := os.ReadFile(filepath.Join(root, "output.txt")); err != nil || string(body) != text {
			t.Fatalf("private workspace file = %q, %v", body, err)
		}
		return session, root
	}
	gone := func(path string) {
		t.Helper()
		deadline := time.Now().Add(testBudget() / 3)
		for {
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s was kept", path)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	removed, removedRoot := private(node, "removed\n")
	archived, archivedRoot := private(node, "archived\n")
	kept, keptRoot := private(node, "kept\n")
	commandFixture(t, node, protocol.Command{Kind: "archive_sessions", Data: protocol.CommandArchiveSessionsPayload{Expected: []protocol.SessionRevision{{Session: archived.ID, Revision: archived.Revision}}}})
	commandFixture(t, node, protocol.Command{Kind: "remove_session", Data: protocol.CommandRemoveSessionPayload{Session: removed.ID, ExpectedRevision: removed.Revision}})
	gone(removedRoot)
	// Cleanup acts on removed sessions only, whichever session it is asked about.
	node.removeSessionWorkspaces([]protocol.SessionID{archived.ID, kept.ID})
	for _, root := range []string{archivedRoot, keptRoot} {
		if _, err := os.Stat(filepath.Join(root, "output.txt")); err != nil {
			t.Fatalf("a remaining session lost its workspace: %v", err)
		}
	}
	// Removing a worktree holds its own root until the command ends, not
	// every effect on the Node: Git may take long.
	change := &workspaceCompletion{}
	removal := protocol.NewRequest(node.ID(), protocol.Command{Kind: "remove_worktree", Data: &protocol.CommandRemoveWorktreePayload{Worktree: kept.Worktree}})
	if _, err := node.workspaceIO(context.Background(), node.ID(), removal, nil, change); err == nil {
		change.close()
		t.Fatal("a private workspace was removed as a project worktree")
	}
	other := make(chan func(), 1)
	go func() { other <- node.locks.effect(archivedRoot) }()
	select {
	case release := <-other:
		release()
		change.close()
	case <-time.After(testBudget() / 3):
		change.close()
		(<-other)()
		t.Fatal("removing a worktree stalled an effect in another root")
	}
	// A directory an earlier process could not remove goes at the next start.
	if err := os.MkdirAll(removedRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(removedRoot, "leftover.txt"), []byte("leftover\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if err := node.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	next, err := startFixtureNode(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Stop(context.Background()) })
	gone(removedRoot)
	for _, root := range []string{archivedRoot, keptRoot} {
		if _, err := os.Stat(filepath.Join(root, "output.txt")); err != nil {
			t.Fatalf("the start sweep removed a remaining session's workspace: %v", err)
		}
	}
}

func TestWorkspaceSessionCleanupRechecksSessionReferencesAfterTakingPathLock(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git executable is required")
	}
	node, err := startFixtureNode(context.Background(), filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Stop(context.Background()) })
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "Initial commit")
	commit := runGit("rev-parse", "HEAD")

	project := commandFixture(t, node, protocol.Command{Kind: "create_project", Data: protocol.ProjectsDraft{
		Name: "Sweep fixture", Path: root, Source: protocol.ProjectsSource{Kind: "local"}, Appearance: protocol.DefaultProjectsAppearance(),
	}}).Data.(protocol.Project)
	var main protocol.WorktreeID
	for _, tree := range snapshotFixture(t, node).Worktrees {
		if tree.Project != nil && *tree.Project == project.ID && tree.Path == root {
			main = tree.ID
			break
		}
	}
	index, err := os.ReadFile(filepath.Join(root, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	unused := commandFixture(t, node, protocol.Command{Kind: "create_managed_worktree", Data: protocol.CommandCreateManagedWorktreePayload{
		Project: project.ID, Source: main, Branch: "sweep-race", ExpectedHead: commit, ExpectedIndex: fmt.Sprintf("%x", blake3.Sum256(index)),
	}}).Data.(protocol.Worktree)

	release := sync.OnceFunc(node.locks.roots(unused.Path))
	defer release()
	key := workspacePath{name: workspaceFileKey(unused.Path, ""), root: true}
	node.locks.mu.Lock()
	original := node.locks.held[key]
	node.locks.mu.Unlock()
	done := make(chan uint32, 1)
	go func() { done <- node.sweepUnusedManagedWorktrees(node.ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		node.locks.mu.Lock()
		waiting := node.locks.held[key] != original
		node.locks.mu.Unlock()
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sweeper did not wait on checkout path lock")
		}
		time.Sleep(5 * time.Millisecond)
	}

	config := protocol.DefaultSessionConfig()
	config.Provider = protocol.NewProviderID()
	config.Model = "fixture"
	config.Mode = protocol.WorkModeCode
	config.Permission = protocol.PermissionProject
	session := commandFixture(t, node, protocol.Command{Kind: "create_session", Data: protocol.CommandCreateSessionPayload{
		Project: &project.ID, Worktree: &unused.ID, Config: &config,
	}}).Data.(protocol.Session)
	release()

	select {
	case removed := <-done:
		if removed != 0 {
			t.Fatalf("removed %d assigned checkouts", removed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sweep blocked")
	}
	if _, err := os.Stat(unused.Path); err != nil {
		t.Fatal(err)
	}
	for _, tree := range snapshotFixture(t, node).Worktrees {
		if tree.ID == session.Worktree {
			return
		}
	}
	t.Fatal("newly assigned worktree missing from catalog")
}
