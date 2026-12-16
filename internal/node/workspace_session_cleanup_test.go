package node

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	workspacegit "github.com/ai-poet/cheaprouter-harness/internal/node/git"
	"github.com/ai-poet/cheaprouter-harness/internal/node/process"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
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

func setupManagedWorktreeFixture(t *testing.T, profile string, bounded bool) (*Node, protocol.Project, string, string, func(branch string) protocol.Worktree) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git executable is required")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	environment := process.NewEnvironment([]string{"PATH=/usr/bin:/bin"})
	options := Options{Environment: &environment, MCP: fixtureMCPOptions()}
	if bounded {
		options.ProjectRoot = root
	}
	node, err := StartWithOptions(context.Background(), profile, options)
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
		Name: "Worktree cleanup fixture", Path: root, Source: protocol.ProjectsSource{Kind: "local"}, Appearance: protocol.DefaultProjectsAppearance(),
	}}).Data.(protocol.Project)
	var main protocol.WorktreeID
	for _, tree := range snapshotFixture(t, node).Worktrees {
		if tree.Project != nil && *tree.Project == project.ID && tree.Path == root {
			main = tree.ID
			break
		}
	}
	createManaged := func(branch string) protocol.Worktree {
		t.Helper()
		index, err := os.ReadFile(filepath.Join(root, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		return commandFixture(t, node, protocol.Command{Kind: "create_managed_worktree", Data: protocol.CommandCreateManagedWorktreePayload{
			Project: project.ID, Source: main, Branch: branch, ExpectedHead: commit, ExpectedIndex: fmt.Sprintf("%x", blake3.Sum256(index)),
		}}).Data.(protocol.Worktree)
	}
	return node, project, root, commit, createManaged
}

func testTerminalLaunch(worktree protocol.WorktreeID) protocol.TerminalLaunch {
	return protocol.TerminalLaunch{
		Worktree:   worktree,
		Access:     protocol.ProcessAccessUnrestricted,
		Viewport:   protocol.TerminalViewport{Columns: 80, Rows: 24},
		Appearance: protocol.TerminalAppearance{ColorScheme: protocol.TerminalColorSchemeLight},
	}
}

func worktreeRegisteredInSnapshot(t *testing.T, node *Node, id protocol.WorktreeID) bool {
	t.Helper()
	for _, tree := range snapshotFixture(t, node).Worktrees {
		if tree.ID == id {
			return true
		}
	}
	return false
}

func countWorktreeRemovedEvents(t *testing.T, node *Node, id protocol.WorktreeID) int {
	t.Helper()
	var count int
	err := node.profile.Store.Node.Read(context.Background(), func(db *sql.Conn) error {
		return db.QueryRowContext(context.Background(),
			"SELECT count(*) FROM events WHERE json_extract(body,'$.kind')='worktree_removed' AND json_extract(body,'$.data.id')=?1",
			id.String()).Scan(&count)
	})
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func hasPendingWorktreeMarker(t *testing.T, node *Node, id protocol.WorktreeID) bool {
	t.Helper()
	var pending []protocol.Worktree
	err := node.profile.Store.Node.Read(context.Background(), func(db *sql.Conn) error {
		var err error
		pending, err = store.ReadPendingManagedWorktreeRemovals(context.Background(), db)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range pending {
		if item.ID == id {
			return true
		}
	}
	return false
}

func TestWorkspaceSessionCleanupTwoPhaseFailureAndCommitRecovery(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	node, project, _, _, createManaged := setupManagedWorktreeFixture(t, profile, false)
	t.Cleanup(func() { _ = node.Stop(context.Background()) })

	// 1. Git removal failure releases the exclusive marker so the worktree stays
	// registered and becomes eligible for retry once cleaned.
	dirty := createManaged("dirty-retry")
	dirtyFile := filepath.Join(dirty.Path, "uncommitted.txt")
	if err := os.WriteFile(dirtyFile, []byte("draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if removed := node.sweepUnusedManagedWorktrees(node.ctx); removed != 0 {
		t.Fatalf("dirty worktree was removed: %d", removed)
	}
	if !worktreeRegisteredInSnapshot(t, node, dirty.ID) || hasPendingWorktreeMarker(t, node, dirty.ID) {
		t.Fatal("failed Git removal left exclusive removal marker behind")
	}
	if _, err := os.Stat(dirtyFile); err != nil {
		t.Fatalf("dirty file lost: %v", err)
	}
	if err := os.Remove(dirtyFile); err != nil {
		t.Fatal(err)
	}
	node.keptWorktrees.mu.Lock()
	delete(node.keptWorktrees.until, dirty.ID)
	node.keptWorktrees.mu.Unlock()
	if removed := node.sweepUnusedManagedWorktrees(node.ctx); removed != 1 {
		t.Fatalf("cleaned worktree retry removed = %d, want 1", removed)
	}
	if _, err := os.Lstat(dirty.Path); !os.IsNotExist(err) {
		t.Fatalf("cleaned worktree path still exists: %v", err)
	}
	if worktreeRegisteredInSnapshot(t, node, dirty.ID) || countWorktreeRemovedEvents(t, node, dirty.ID) != 1 {
		t.Fatal("cleaned worktree removal was not finalized")
	}

	// 2. Final DB commit failure after disk removal retains exclusive marker,
	// blocks new session/terminal bindings, does not report false success, and
	// recovers on the next sweep.
	commitFail := createManaged("commit-fail")
	node.keptWorktrees.setBeforeComplete(func(id protocol.WorktreeID) error {
		if id == commitFail.ID {
			return errors.New("simulated completion write failure")
		}
		return nil
	})
	if ok := node.removeUnusedWorktree(commitFail); ok {
		t.Fatal("removeUnusedWorktree reported true when final DB transaction failed")
	}
	if _, err := os.Lstat(commitFail.Path); !os.IsNotExist(err) {
		t.Fatalf("expected disk checkout to be gone before final commit failed: %v", err)
	}
	if !hasPendingWorktreeMarker(t, node, commitFail.ID) || worktreeRegisteredInSnapshot(t, node, commitFail.ID) {
		t.Fatal("pending marker must remain active and hide the deleted worktree after commit rollback")
	}
	if countWorktreeRemovedEvents(t, node, commitFail.ID) != 0 {
		t.Fatal("rolled-back completion emitted worktree_removed prematurely")
	}

	// Neither create_session nor create_terminal may bind the half-removed checkout.
	cfg := protocol.DefaultSessionConfig()
	cfg.Provider = protocol.NewProviderID()
	cfg.Model = "fixture"
	cfg.Mode = protocol.WorkModeCode
	cfg.Permission = protocol.PermissionProject
	sessionResp := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "create_session",
		Data: protocol.CommandCreateSessionPayload{Project: &project.ID, Worktree: &commitFail.ID, Config: &cfg},
	}))
	if sessionResp.Fault == nil || sessionResp.Fault.Code != protocol.ErrorCodeNotFound {
		t.Fatalf("create_session fault = %+v, want not_found", sessionResp.Fault)
	}
	termResp := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "create_terminal",
		Data: testTerminalLaunch(commitFail.ID),
	}))
	if termResp.Fault == nil || termResp.Fault.Code != protocol.ErrorCodeNotFound {
		t.Fatalf("create_terminal fault = %+v, want not_found", termResp.Fault)
	}

	node.keptWorktrees.setBeforeComplete(nil)
	if removed := node.sweepUnusedManagedWorktrees(node.ctx); removed != 1 {
		t.Fatalf("recovery sweep removed = %d, want 1", removed)
	}
	if hasPendingWorktreeMarker(t, node, commitFail.ID) || countWorktreeRemovedEvents(t, node, commitFail.ID) != 1 {
		t.Fatal("recovery sweep did not finalize pending removal and publish event")
	}

	// 3. Context cancellation during final DB commit leaves pending marker and recovers cleanly.
	cancelTarget := createManaged("cancel-commit")
	sweepCtx, cancelSweep := context.WithCancel(node.ctx)
	defer cancelSweep()
	node.keptWorktrees.setBeforeComplete(func(id protocol.WorktreeID) error {
		if id == cancelTarget.ID {
			cancelSweep()
		}
		return nil
	})
	if removed := node.sweepUnusedManagedWorktrees(sweepCtx); removed != 0 {
		t.Fatalf("cancelled completion sweep reported removed = %d, want 0", removed)
	}
	node.keptWorktrees.setBeforeComplete(nil)
	if !hasPendingWorktreeMarker(t, node, cancelTarget.ID) {
		t.Fatal("cancelled completion did not retain pending marker")
	}
	if removed := node.sweepUnusedManagedWorktrees(node.ctx); removed != 1 {
		t.Fatalf("post-cancel recovery sweep removed = %d, want 1", removed)
	}
	if hasPendingWorktreeMarker(t, node, cancelTarget.ID) || countWorktreeRemovedEvents(t, node, cancelTarget.ID) != 1 {
		t.Fatal("post-cancel recovery sweep did not record worktree_removed")
	}
}

func TestWorkspaceSessionCleanupStartupRecoveryPendingMarkers(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	node, project, root, commit, createManaged := setupManagedWorktreeFixture(t, profile, false)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = node.Stop(context.Background())
		}
	})

	existingClean := createManaged("startup-clean")
	existingDirty := createManaged("startup-dirty")
	alreadyGone := createManaged("startup-gone")

	// Also register a non-managed worktree outside core.Worktrees(root) to prove
	// startup recovery checks expected managed path confinement before touching disk.
	unmanagedPath := filepath.Join(filepath.Dir(root), "external-worktree")
	unmanaged := commandFixture(t, node, protocol.Command{Kind: "create_worktree", Data: protocol.CommandCreateWorktreePayload{
		Project: project.ID, Path: unmanagedPath, Branch: "startup-unmanaged", Commit: commit,
	}}).Data.(protocol.Worktree)

	dirtyFile := filepath.Join(existingDirty.Path, "keep.txt")
	if err := os.WriteFile(dirtyFile, []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Reserve all four before Git runs, then simulate a crash between the
	// deletion of alreadyGone and its completion transaction.
	for _, target := range []protocol.Worktree{existingClean, existingDirty, alreadyGone, unmanaged} {
		markCheckoutPending(t, node, target)
	}
	status, err := node.git.Status(context.Background(), alreadyGone.Path)
	if err != nil || status.Head == nil || status.Branch == nil {
		t.Fatalf("git status alreadyGone: %v", err)
	}
	if err := node.git.RemoveWorktree(context.Background(), alreadyGone.Path, *status.Head, *status.Branch); err != nil {
		t.Fatalf("git remove alreadyGone: %v", err)
	}
	stopped = true
	if err := node.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}

	restarted, err := startFixtureNode(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Stop(context.Background()) })

	deadline := time.Now().Add(testBudget() / 2)
	for {
		doneClean := !hasPendingWorktreeMarker(t, restarted, existingClean.ID)
		doneDirty := !hasPendingWorktreeMarker(t, restarted, existingDirty.ID)
		doneGone := !hasPendingWorktreeMarker(t, restarted, alreadyGone.ID)
		doneUnmanaged := !hasPendingWorktreeMarker(t, restarted, unmanaged.ID)
		if doneClean && doneDirty && doneGone && doneUnmanaged {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("startup sweep did not process all pending markers (clean=%t dirty=%t gone=%t unmanaged=%t)",
				doneClean, doneDirty, doneGone, doneUnmanaged)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if _, err := os.Lstat(existingClean.Path); !os.IsNotExist(err) {
		t.Fatalf("existingClean directory remained after startup recovery: %v", err)
	}
	if worktreeRegisteredInSnapshot(t, restarted, existingClean.ID) || countWorktreeRemovedEvents(t, restarted, existingClean.ID) != 1 {
		t.Fatal("existingClean was not finalized with worktree_removed event")
	}

	if worktreeRegisteredInSnapshot(t, restarted, alreadyGone.ID) || countWorktreeRemovedEvents(t, restarted, alreadyGone.ID) != 1 {
		t.Fatal("alreadyGone was not finalized with worktree_removed event")
	}

	if body, err := os.ReadFile(dirtyFile); err != nil || string(body) != "dirty\n" {
		t.Fatalf("existingDirty file not preserved: %q, %v", body, err)
	}
	if !worktreeRegisteredInSnapshot(t, restarted, existingDirty.ID) || countWorktreeRemovedEvents(t, restarted, existingDirty.ID) != 0 {
		t.Fatal("existingDirty should release marker, stay registered, and emit no removal event")
	}

	if _, err := os.Stat(unmanaged.Path); err != nil {
		t.Fatalf("unmanaged worktree directory was deleted by managed recovery: %v", err)
	}
	if !worktreeRegisteredInSnapshot(t, restarted, unmanaged.ID) || countWorktreeRemovedEvents(t, restarted, unmanaged.ID) != 0 {
		t.Fatal("unmanaged worktree should release marker and remain registered")
	}
}

func TestWorkspaceSessionCleanupTerminalReferenceAndLaunchRace(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	node, _, _, _, createManaged := setupManagedWorktreeFixture(t, profile, false)
	t.Cleanup(func() { _ = node.Stop(context.Background()) })

	withTerminal := createManaged("with-terminal")
	term := commandFixture(t, node, protocol.Command{Kind: "create_terminal", Data: testTerminalLaunch(withTerminal.ID)}).Data.(protocol.TerminalInfo)

	var unused bool
	if err := node.profile.Store.Node.Read(context.Background(), func(db *sql.Conn) error {
		var err error
		unused, err = store.ManagedWorktreeUnused(context.Background(), db, withTerminal)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if unused {
		t.Fatal("ManagedWorktreeUnused reported true while a terminal referenced the worktree")
	}
	if removed := node.sweepUnusedManagedWorktrees(node.ctx); removed != 0 {
		t.Fatalf("sweep removed worktree with active terminal: %d", removed)
	}
	if _, err := os.Stat(withTerminal.Path); err != nil {
		t.Fatalf("worktree with active terminal was deleted: %v", err)
	}

	// Closing the terminal releases the reference so cleanup can collect the worktree.
	commandFixture(t, node, protocol.Command{Kind: "close_terminal", Data: protocol.CommandCloseTerminalPayload{
		Worktree: withTerminal.ID, Terminal: term.ID,
	}})
	if removed := node.sweepUnusedManagedWorktrees(node.ctx); removed != 1 {
		t.Fatalf("sweep after closing terminal removed = %d, want 1", removed)
	}

	// Concurrent terminal launch while removal holds the path lock waits and
	// then refuses to spawn a PTY in the removed checkout.
	racing := createManaged("terminal-race")
	enteredCommit := make(chan struct{})
	allowCommit := make(chan struct{})
	var once sync.Once
	node.keptWorktrees.setBeforeComplete(func(id protocol.WorktreeID) error {
		if id == racing.ID {
			once.Do(func() { close(enteredCommit) })
			<-allowCommit
		}
		return nil
	})
	defer node.keptWorktrees.setBeforeComplete(nil)

	sweepDone := make(chan uint32, 1)
	go func() {
		sweepDone <- node.sweepUnusedManagedWorktrees(node.ctx)
	}()

	select {
	case <-enteredCommit:
	case <-time.After(5 * time.Second):
		close(allowCommit)
		t.Fatal("cleanup did not enter completion phase")
	}

	termResult := make(chan *protocol.Fault, 1)
	go func() {
		resp := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
			Kind: "create_terminal", Data: testTerminalLaunch(racing.ID),
		}))
		termResult <- resp.Fault
	}()

	// Give create_terminal a moment to reach the root lock while cleanup holds it.
	time.Sleep(25 * time.Millisecond)
	close(allowCommit)

	select {
	case removed := <-sweepDone:
		if removed != 1 {
			t.Fatalf("racing sweep removed = %d, want 1", removed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("racing sweep blocked")
	}

	select {
	case fault := <-termResult:
		if fault == nil || fault.Code != protocol.ErrorCodeNotFound {
			t.Fatalf("concurrent create_terminal fault = %+v, want not_found", fault)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent create_terminal blocked")
	}
}

func markCheckoutPending(t *testing.T, node *Node, tree protocol.Worktree) {
	t.Helper()
	var capture store.WorkspaceGitCapture
	if err := node.profile.Store.Node.Read(t.Context(), func(db *sql.Conn) error {
		var err error
		capture, err = store.PrepareWorkspaceWorktreeRemoval(t.Context(), db, tree.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	checkout, err := node.inspectCheckout(t.Context(), capture.Project.Path, tree.Path, capture.Checkout)
	if err != nil || checkout == nil {
		t.Fatalf("capture checkout: %v", err)
	}
	if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
		ok, err := store.BeginManagedWorktreeRemoval(t.Context(), db, tree, *checkout)
		if err == nil && !ok {
			return errors.New("checkout was not reserved")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceSessionCleanupBoundedRecovery(t *testing.T) {
	node, project, root, commit, create := setupManagedWorktreeFixture(t, filepath.Join(t.TempDir(), "profile"), true)
	defer node.Stop(context.Background())
	tree := create("bounded-recovery")
	node.keptWorktrees.setBeforeComplete(func(protocol.WorktreeID) error { return errors.New("rollback completion") })
	if node.removeUnusedWorktree(tree) {
		t.Fatal("reported success after rollback")
	}
	node.keptWorktrees.setBeforeComplete(nil)
	if _, err := os.Lstat(tree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected absent leaf after Git removal: %v", err)
	}
	requirePending := func() {
		t.Helper()
		if !hasPendingWorktreeMarker(t, node, tree.ID) || worktreeRegisteredInSnapshot(t, node, tree.ID) || countWorktreeRemovedEvents(t, node, tree.ID) != 0 {
			t.Fatal("uncertain outcome lost the reservation or published a removal")
		}
	}
	requirePending()
	// Even explicit creation cannot overwrite a pending removal.
	resp := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{Kind: "create_worktree",
		Data: protocol.CommandCreateWorktreePayload{Project: project.ID, Path: tree.Path, Branch: "replacement", Commit: commit}}))
	if resp.Fault == nil || resp.Fault.Code != protocol.ErrorCodeConflict {
		t.Fatalf("creation at pending path: %+v", resp)
	}
	for _, path := range []string{filepath.Join(root, ".git"), filepath.Dir(tree.Path)} {
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		if node.recoverPendingManagedWorktree(t.Context(), tree) {
			t.Fatalf("completed while %s was unavailable", path)
		}
		requirePending()
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}
	if !node.recoverPendingManagedWorktree(t.Context(), tree) || hasPendingWorktreeMarker(t, node, tree.ID) ||
		worktreeRegisteredInSnapshot(t, node, tree.ID) || countWorktreeRemovedEvents(t, node, tree.ID) != 1 {
		t.Fatal("absent leaf under the restored trusted parent was not finalized exactly once")
	}
}

func TestWorkspaceSessionCleanupRejectsRedirectAndForeignCheckout(t *testing.T) {
	node, _, root, _, create := setupManagedWorktreeFixture(t, filepath.Join(t.TempDir(), "profile"), true)
	defer node.Stop(context.Background())
	target, victim := create("target"), create("victim")
	if err := os.Rename(target.Path, target.Path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim.Path, target.Path); err != nil {
		t.Skip("symbolic links unavailable:", err)
	}
	check := func(pending bool) {
		t.Helper()
		if node.cleanupManagedWorktree(t.Context(), target, pending) || hasPendingWorktreeMarker(t, node, target.ID) != pending ||
			worktreeRegisteredInSnapshot(t, node, target.ID) == pending || countWorktreeRemovedEvents(t, node, target.ID) != 0 {
			t.Fatal("cleanup changed an unverified registration")
		}
		for _, path := range []string{victim.Path, target.Path} {
			if _, err := os.Stat(filepath.Join(path, "README.md")); err != nil {
				t.Fatalf("lost checkout at %s: %v", path, err)
			}
		}
	}
	check(false)
	if err := os.Remove(target.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(target.Path+".saved", target.Path); err != nil {
		t.Fatal(err)
	}
	markCheckoutPending(t, node, target)
	if err := os.Rename(target.Path, target.Path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim.Path, target.Path); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := os.Remove(target.Path); err != nil {
		t.Fatal(err)
	}
	// A real clean linked checkout at the exact path, but in another repo.
	foreign := filepath.Join(root, "foreign")
	for _, args := range [][]string{{"clone", "--local", root, foreign}, {"-C", foreign, "worktree", "add", "-b", "foreign", target.Path}} {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", args[0], err, out)
		}
	}
	check(true)
}

func TestWorkspaceSessionCleanupPinsCheckout(t *testing.T) {
	node, _, root, commit, create := setupManagedWorktreeFixture(t, filepath.Join(t.TempDir(), "profile"), true)
	defer node.Stop(context.Background())
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "worktree"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git worktree %v: %v: %s", args, err, out)
		}
	}
	requireKept := func(tree protocol.Worktree, pending bool) {
		t.Helper()
		if hasPendingWorktreeMarker(t, node, tree.ID) != pending || worktreeRegisteredInSnapshot(t, node, tree.ID) == pending ||
			countWorktreeRemovedEvents(t, node, tree.ID) != 0 {
			t.Fatal("unverified removal changed registration or recovery state")
		}
		if body, err := os.ReadFile(filepath.Join(tree.Path, "README.md")); err != nil || string(body) != "fixture\n" {
			t.Fatalf("checkout was not preserved: %q, %v", body, err)
		}
	}

	for _, scenario := range []string{"pending", "commit-failed", "manual"} {
		t.Run(scenario, func(t *testing.T) {
			tree := create(scenario)
			branch := scenario + "-replacement"
			replacement := filepath.Join(root, branch)
			git("add", "-b", branch, replacement, commit)
			if scenario == "commit-failed" {
				node.keptWorktrees.setBeforeComplete(func(protocol.WorktreeID) error { return errors.New("rollback completion") })
				if node.removeUnusedWorktree(tree) {
					t.Fatal("reported success after rollback")
				}
				node.keptWorktrees.setBeforeComplete(nil)
			} else {
				if scenario == "pending" {
					markCheckoutPending(t, node, tree)
				}
				git("move", tree.Path, tree.Path+".saved")
			}
			git("move", replacement, tree.Path)
			if scenario == "manual" {
				// Even the replacement's current branch and HEAD do not identify
				// it as the registered checkout.
				resp := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
					Kind: "remove_worktree", Data: protocol.CommandRemoveWorktreePayload{
						Worktree: tree.ID, ExpectedHead: commit, ExpectedBranch: branch,
					},
				}))
				if resp.Fault == nil || resp.Fault.Code != protocol.ErrorCodeConflict {
					t.Fatalf("manual removal accepted replacement: %+v", resp)
				}
			} else if node.recoverPendingManagedWorktree(t.Context(), tree) {
				t.Fatal("recovery removed a different checkout in the same repository")
			}
			requireKept(tree, scenario != "manual")
		})
	}
	t.Run("legacy registration", func(t *testing.T) {
		tree := create("legacy-registered")
		git("move", tree.Path, tree.Path+".saved")
		git("add", "-b", "legacy-replacement", tree.Path, commit)
		if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
			_, err := db.ExecContext(t.Context(), "DELETE FROM agent_state WHERE owner='node' AND key=?1", "sailry.worktree.checkout."+tree.ID.String())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if removed := node.sweepUnusedManagedWorktrees(t.Context()); removed != 0 {
			t.Fatalf("sweep removed %d unverified checkouts", removed)
		}
		requireKept(tree, false)
		resp := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
			Kind: "remove_worktree", Data: protocol.CommandRemoveWorktreePayload{
				Worktree: tree.ID, ExpectedHead: commit, ExpectedBranch: "legacy-replacement",
			},
		}))
		if resp.Fault == nil || resp.Fault.Code != protocol.ErrorCodeConflict || !strings.Contains(resp.Fault.Message, "identity") {
			t.Fatalf("expected missing identity conflict, got %+v", resp)
		}
		requireKept(tree, false)
	})
	t.Run("reservation without registration identity", func(t *testing.T) {
		tree := create("legacy-reserved")
		markCheckoutPending(t, node, tree)
		if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
			_, err := db.ExecContext(t.Context(), "DELETE FROM agent_state WHERE owner='node' AND key=?1", "sailry.worktree.checkout."+tree.ID.String())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if node.recoverPendingManagedWorktree(t.Context(), tree) {
			t.Fatal("a reservation alone authorized removal")
		}
		requireKept(tree, true)
	})
	t.Run("legacy pending", func(t *testing.T) {
		tree := create("legacy")
		markCheckoutPending(t, node, tree)
		if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
			_, err := db.ExecContext(t.Context(), "UPDATE agent_state SET body='1' WHERE owner='node' AND key=?1", "sailry.worktree.removing."+tree.ID.String())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if removed := node.sweepUnusedManagedWorktrees(t.Context()); removed != 0 {
			t.Fatalf("sweep removed %d unverified checkouts", removed)
		}
		requireKept(tree, true)
	})
}

func TestLinkedProjectManagedCheckout(t *testing.T) {
	node, _, root, commit, _ := setupManagedWorktreeFixture(t, filepath.Join(t.TempDir(), "profile"), true)
	defer node.Stop(context.Background())
	linked, err := node.git.CreateWorktree(t.Context(), root, filepath.Join(root, "linked"), "linked", commit)
	if err != nil {
		t.Fatal(err)
	}
	project := commandFixture(t, node, protocol.Command{Kind: "register_project", Data: protocol.CommandRegisterProjectPayload{
		Name: "Linked", Path: linked,
	}}).Data.(protocol.Project)
	var source protocol.WorktreeID
	for _, tree := range snapshotFixture(t, node).Worktrees {
		if tree.Path == linked && tree.Main {
			source = tree.ID
		}
	}
	create := func(branch string) protocol.Worktree {
		t.Helper()
		return commandFixture(t, node, protocol.Command{Kind: "create_managed_worktree", Data: protocol.CommandCreateManagedWorktreePayload{
			Project: project.ID, Source: source, Branch: branch, Base: &commit,
		}}).Data.(protocol.Worktree)
	}
	tree := create("manual-child")
	remove := protocol.Command{Kind: "remove_worktree", Data: protocol.CommandRemoveWorktreePayload{
		Worktree: tree.ID, ExpectedHead: commit, ExpectedBranch: "manual-child",
	}}
	// Repoint the project to another repository without changing the child.
	marker := filepath.Join(linked, ".git")
	original, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	foreign, _ := createGitWorktreeFixture(t, "")
	if err := os.WriteFile(marker, []byte("gitdir: "+filepath.Join(foreign, ".git")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	resp := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), remove))
	if resp.Fault == nil || resp.Fault.Code != protocol.ErrorCodeConflict || node.removeUnusedWorktree(tree) {
		t.Fatalf("foreign project did not block removal: %+v", resp)
	}
	if err := os.WriteFile(marker, original, 0600); err != nil {
		t.Fatal(err)
	}
	commandFixture(t, node, remove)
	auto := create("auto-child")
	if !node.removeUnusedWorktree(auto) {
		t.Fatal("automatic removal failed for a linked project")
	}
	for _, child := range []protocol.Worktree{tree, auto} {
		if _, err := os.Lstat(child.Path); !os.IsNotExist(err) || countWorktreeRemovedEvents(t, node, child.ID) != 1 {
			t.Fatalf("child %s was not removed exactly once: %v", child.ID, err)
		}
	}
}

func TestProjectPathPinnedUntilCheckoutRemoval(t *testing.T) {
	node, project, root, commit, create := setupManagedWorktreeFixture(t, filepath.Join(t.TempDir(), "profile"), false)
	defer node.Stop(context.Background())
	next, err := node.git.CreateWorktree(t.Context(), root, filepath.Join(root, "next"), "next", commit)
	if err != nil {
		t.Fatal(err)
	}
	move := protocol.Command{Kind: "update_project", Data: protocol.CommandUpdateProjectPayload{
		Expected: project, Name: project.Name, Appearance: project.Appearance, Path: next,
	}}
	requirePinned := func() {
		t.Helper()
		resp := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), move))
		if resp.Fault == nil || resp.Fault.Code != protocol.ErrorCodeConflict {
			t.Fatalf("project relocation was not refused: %+v", resp)
		}
	}
	tree := create("pinned")
	requirePinned()
	markCheckoutPending(t, node, tree)
	requirePinned()
	if !node.recoverPendingManagedWorktree(t.Context(), tree) {
		t.Fatal("refused move broke checkout recovery")
	}
	if got := commandFixture(t, node, move).Data.(protocol.Project); got.Path != next {
		t.Fatalf("project path after removal = %s", got.Path)
	}
}

func TestWorkspaceSessionCleanupRegistrationWhileRemoving(t *testing.T) {
	node, project, _, _, create := setupManagedWorktreeFixture(t, filepath.Join(t.TempDir(), "profile"), false)
	defer node.Stop(context.Background())
	tree := create("wait-registration")
	register := func(tree protocol.Worktree) protocol.Request {
		return protocol.NewRequest(node.ID(), protocol.Command{Kind: "register_worktree", Data: protocol.CommandRegisterWorktreePayload{
			Project: project.ID, Path: tree.Path,
		}})
	}
	release := sync.OnceFunc(node.locks.change(tree.Path))
	defer release()
	job, err := node.Dispatch(t.Context(), node.ID(), register(tree))
	if err != nil {
		t.Fatal(err)
	}
	// While we hold a read lock, TryRLock fails only once the registration
	// writer is queued, after its first path observation.
	deadline := time.Now().Add(5 * time.Second)
	for node.locks.registry.TryRLock() {
		node.locks.registry.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("registration did not wait for cleanup")
		}
		time.Sleep(time.Millisecond)
	}
	if err := os.Rename(tree.Path, tree.Path+".gone"); err != nil {
		t.Fatal(err)
	}
	release()
	if resp := <-job.Completion; resp.Fault == nil {
		t.Fatal("registration accepted a vanished path")
	}
	if err := os.Rename(tree.Path+".gone", tree.Path); err != nil {
		t.Fatal(err)
	}
	markCheckoutPending(t, node, tree)
	reject := func() {
		t.Helper()
		resp := dispatchFixture(t, node, node.ID(), register(tree))
		if resp.Fault == nil || resp.Fault.Code != protocol.ErrorCodeConflict || worktreeRegisteredInSnapshot(t, node, tree.ID) {
			t.Fatalf("registration reopened a reserved checkout: %+v", resp)
		}
	}
	reject()
	if !hasPendingWorktreeMarker(t, node, tree.ID) {
		t.Fatal("registration erased the recovery marker")
	}
	tree = create("removed-registration")
	if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
		_, err := db.ExecContext(t.Context(), "INSERT INTO removed_worktrees(worktree) VALUES(?1)", tree.ID.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reject()
}

func TestWorkspaceSessionCleanupRollbackPublishesWithoutBlockingGit(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	node, _, root, _, create := setupManagedWorktreeFixture(t, profile, false)
	tree := create("rollback-projection")
	if err := node.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	var once sync.Once
	run := func(ctx context.Context, dir string, args []string, _ []byte) (workspacegit.CommandResult, error) {
		if dir == tree.Path {
			once.Do(func() { close(entered) })
			select {
			case <-ctx.Done():
			case <-resume:
			}
		}
		return workspacegit.CommandResult{}, errors.New("Git inspection refused")
	}
	environment := process.NewEnvironment([]string{"PATH=/usr/bin:/bin"})
	restarted, err := StartWithOptions(context.Background(), profile, Options{
		ProjectRoot: root, Environment: &environment, MCP: fixtureMCPOptions(), Git: workspacegit.Options{Run: run},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Stop(context.Background())
	defer release()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("startup did not reach Git")
	}
	available := make(chan struct{})
	go func() {
		unlock := restarted.agent.LockPublication()
		unlock()
		close(available)
	}()
	select {
	case <-available:
	case <-time.After(3 * time.Second):
		t.Fatal("Git held the publication lock")
	}
	snapshot := snapshotFixture(t, restarted)
	for _, item := range snapshot.Worktrees {
		if item.ID == tree.ID {
			t.Fatal("snapshot exposed a reserved checkout")
		}
	}
	release()
	restarted.locks.roots(tree.Path)()
	if !worktreeRegisteredInSnapshot(t, restarted, tree.ID) || hasPendingWorktreeMarker(t, restarted, tree.ID) {
		t.Fatal("rollback did not restore the visible checkout")
	}
	var count int
	if err := restarted.profile.Store.Node.Read(t.Context(), func(db *sql.Conn) error {
		return db.QueryRowContext(t.Context(), `SELECT count(*) FROM events WHERE cursor>?1
 AND json_extract(body,'$.kind')='worktree_registered' AND json_extract(body,'$.data.id')=?2
 AND json_extract(body,'$.data.path')=?3`, snapshot.Cursor, tree.ID.String(), tree.Path).Scan(&count)
	}); err != nil || count != 1 {
		t.Fatalf("missing registration after the in-flight snapshot: count=%d err=%v", count, err)
	}
}
