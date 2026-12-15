package node

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const worktreeCleanupCooldown = time.Minute

// Concurrent session removals and the startup sweep can select the same target.
// Only automatic cleanup consults this state; no timer schedules another removal.
type keptWorktrees struct {
	mu             sync.Mutex
	until          map[protocol.WorktreeID]time.Time
	nextPrune      time.Time
	beforeComplete func(protocol.WorktreeID) error
}

func (kept *keptWorktrees) setBeforeComplete(fn func(protocol.WorktreeID) error) {
	kept.mu.Lock()
	kept.beforeComplete = fn
	kept.mu.Unlock()
}

func (kept *keptWorktrees) runBeforeComplete(id protocol.WorktreeID) error {
	kept.mu.Lock()
	fn := kept.beforeComplete
	kept.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(id)
}

func (kept *keptWorktrees) contains(id protocol.WorktreeID, now time.Time) bool {
	kept.mu.Lock()
	defer kept.mu.Unlock()
	return now.Before(kept.until[id])
}

func (kept *keptWorktrees) remember(id protocol.WorktreeID, now time.Time) time.Time {
	kept.mu.Lock()
	defer kept.mu.Unlock()
	until := now.Add(worktreeCleanupCooldown)
	if kept.until == nil {
		kept.until = make(map[protocol.WorktreeID]time.Time)
	}
	if !now.Before(kept.nextPrune) {
		maps.DeleteFunc(kept.until, func(_ protocol.WorktreeID, deadline time.Time) bool { return !now.Before(deadline) })
		kept.nextPrune = until
	}
	kept.until[id] = until
	return until
}

// removeSessionWorkspaces removes what removed sessions alone used. The
// private workspace of a session without a project goes with the session. A
// managed Git worktree goes when Git removes it as it would for the user:
// clean, on a branch, unlocked and with no operation under way. Any other
// managed worktree is kept for the worktree manager, where it shows as unused.
// Archiving removes nothing.
func (node *Node) removeSessionWorkspaces(sessions []protocol.SessionID) {
	if node.begin() != nil {
		return
	}
	defer node.work.Done()
	var leftovers []store.SessionLeftover
	err := node.profile.Store.Node.Read(node.ctx, func(db *sql.Conn) error {
		var err error
		leftovers, err = store.ReadSessionLeftovers(node.ctx, db, sessions)
		return err
	})
	if err != nil {
		if node.ctx.Err() == nil {
			slog.Error("session workspace cleanup failed", "error", err)
		}
		return
	}
	profile := node.profile.Ownership.Path
	attempted := make(map[protocol.WorktreeID]bool)
	for _, leftover := range leftovers {
		switch tree := leftover.Worktree; {
		case tree.Project == nil && tree.Path == core.SessionWorkspace(profile, leftover.Session):
			node.removePrivateWorkspace(leftover.Session, tree.Path)
		case tree.Project != nil && !attempted[tree.ID]:
			attempted[tree.ID] = true
			node.removeUnusedWorktree(tree)
		}
	}
}

func (node *Node) removePrivateWorkspace(session protocol.SessionID, path string) {
	node.transfers.Remove(path)
	node.watches.remove(path)
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err == nil {
		err = parent.RemoveAll(session.String())
		_ = parent.Close()
	}
	// A directory still in use stays for the sweep at the next start.
	if err != nil && !os.IsNotExist(err) {
		slog.Warn("session workspace kept", "session", session.String(), "error", err)
	}
}

func (node *Node) removeUnusedWorktree(tree protocol.Worktree) bool {
	return node.removeUnusedWorktreeAt(node.ctx, tree)
}

func (node *Node) removeUnusedWorktreeAt(ctx context.Context, tree protocol.Worktree) bool {
	if node.git == nil {
		return false
	}
	// Removing a worktree changes which roots exist, as remove_worktree does,
	// and like it holds the root from Git's local work to the row: the root
	// goes on disk before its row, and no effect may run in it in between.
	// A project command waits too, so the path read below stays the root.
	release := node.locks.change(tree.Path)
	defer release()
	if node.keptWorktrees.contains(tree.ID, time.Now()) {
		return false
	}
	var capture store.WorkspaceGitCapture
	err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		var err error
		capture, err = store.PrepareWorkspaceWorktreeRemoval(ctx, db, tree.ID)
		return err
	})
	if err != nil || capture.Worktree.Path != tree.Path || capture.Worktree.Path != filepath.Join(core.Worktrees(capture.Project.Path), tree.ID.String()) || node.activeWorkspaceCommands(ctx, tree.ID) {
		return false
	}
	path, err := node.boundedProjectPath(capture.Worktree.Path)
	if err != nil {
		return false
	}
	projectPath, err := node.boundedProjectPath(capture.Project.Path)
	if err != nil {
		return false
	}
	// Reserve exclusive removal state in a pure database transaction first so
	// slow Git commands never hold the single SQLite writer or leave deleted
	// checkouts bound after a rolled-back batch.
	unlock := node.agent.LockPublication()
	defer unlock()
	var marked bool
	err = node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error {
		var err error
		marked, err = store.BeginManagedWorktreeRemoval(ctx, db, tree)
		return err
	})
	if err != nil || !marked {
		return false
	}
	return node.finishMarkedWorktreeRemoval(ctx, tree, projectPath, path, false)
}

func (node *Node) finishMarkedWorktreeRemoval(ctx context.Context, tree protocol.Worktree, projectPath, path string, allowMissingDir bool) bool {
	abortMarker := func() {
		abortCtx := ctx
		if node.ctx.Err() == nil {
			abortCtx = context.WithoutCancel(ctx)
		}
		if abortErr := node.profile.Store.Node.Write(abortCtx, func(db *sql.Conn) error {
			return store.AbortManagedWorktreeRemoval(abortCtx, db, tree.ID)
		}); abortErr != nil && node.ctx.Err() == nil {
			slog.Error("managed worktree marker release failed", "worktree", tree.ID.String(), "error", abortErr)
		}
	}

	needGitRemove := true
	if allowMissingDir {
		if _, statErr := os.Lstat(path); os.IsNotExist(statErr) {
			projInfo, projErr := os.Stat(projectPath)
			if projErr != nil || !projInfo.IsDir() {
				abortMarker()
				node.keptWorktrees.remember(tree.ID, time.Now())
				return false
			}
			needGitRemove = false
		} else if statErr != nil {
			abortMarker()
			until := node.keptWorktrees.remember(tree.ID, time.Now())
			slog.Info("managed worktree kept", "worktree", tree.ID.String(), "path", path, "reason", statErr, "auto_cleanup_not_before", until)
			return false
		}
	}

	if needGitRemove {
		status, statusErr := node.git.Status(ctx, path)
		if statusErr != nil || status.Head == nil || status.Branch == nil {
			abortMarker()
			node.keptWorktrees.remember(tree.ID, time.Now())
			return false
		}
		node.transfers.Remove(path)
		if removalErr := node.git.RemoveWorktree(ctx, path, *status.Head, *status.Branch); removalErr != nil {
			if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
				abortMarker()
				until := node.keptWorktrees.remember(tree.ID, time.Now())
				slog.Info("managed worktree kept", "worktree", tree.ID.String(), "path", path, "reason", removalErr, "auto_cleanup_not_before", until)
				return false
			}
			if ctx.Err() != nil {
				return false
			}
		}
	}

	err := node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error {
		if err := node.keptWorktrees.runBeforeComplete(tree.ID); err != nil {
			return err
		}
		changes, err := store.CompleteManagedWorktreeRemoval(ctx, db, tree.ID)
		if err == nil {
			_, err = store.RecordEvents(ctx, db, node.ID(), changes)
		}
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("removed worktree was not recorded", "worktree", tree.ID.String(), "error", err)
		}
		return false
	}
	node.watches.remove(path)
	node.publish()
	node.removeCodeIndexes(tree.ID)
	return true
}

func (node *Node) recoverPendingManagedWorktree(ctx context.Context, tree protocol.Worktree) bool {
	if node.git == nil {
		return false
	}
	release := node.locks.change(tree.Path)
	defer release()
	if node.keptWorktrees.contains(tree.ID, time.Now()) {
		return false
	}
	var (
		capture store.WorkspaceGitCapture
		pending bool
	)
	err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		var err error
		capture, pending, err = store.PreparePendingWorktreeRemoval(ctx, db, tree.ID)
		return err
	})
	if err == nil && !pending {
		return false
	}
	activeCmd := err == nil && node.activeWorkspaceCommands(ctx, tree.ID)
	expectedPath := err == nil && capture.Worktree.Path == tree.Path && capture.Worktree.Path == filepath.Join(core.Worktrees(capture.Project.Path), tree.ID.String())
	var path, projectPath string
	var pathErr error
	if expectedPath && !activeCmd {
		path, pathErr = node.boundedProjectPath(capture.Worktree.Path)
		if pathErr == nil {
			projectPath, pathErr = node.boundedProjectPath(capture.Project.Path)
		}
	}
	unlock := node.agent.LockPublication()
	defer unlock()
	if err != nil || activeCmd || !expectedPath || pathErr != nil {
		abortCtx := ctx
		if node.ctx.Err() == nil {
			abortCtx = context.WithoutCancel(ctx)
		}
		_, statErr := os.Lstat(tree.Path)
		dirExists := statErr == nil
		_ = node.profile.Store.Node.Write(abortCtx, func(db *sql.Conn) error {
			if dirExists || activeCmd {
				return store.AbortManagedWorktreeRemoval(abortCtx, db, tree.ID)
			}
			return store.ClearPendingManagedWorktreeMarker(abortCtx, db, tree.ID)
		})
		node.keptWorktrees.remember(tree.ID, time.Now())
		if ctx.Err() == nil {
			reason := err
			if reason == nil {
				reason = pathErr
			}
			if reason == nil && activeCmd {
				reason = errors.New("worktree has active commands")
			}
			if reason == nil && !expectedPath {
				reason = errors.New("worktree path is not managed")
			}
			slog.Warn("pending worktree removal skipped", "worktree", tree.ID.String(), "error", reason)
		}
		return false
	}
	return node.finishMarkedWorktreeRemoval(ctx, tree, projectPath, path, true)
}

func (node *Node) sweepUnusedManagedWorktrees(ctx context.Context) uint32 {
	if node.git == nil {
		return 0
	}
	var pending []protocol.Worktree
	err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		var err error
		pending, err = store.ReadPendingManagedWorktreeRemovals(ctx, db)
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("pending worktree recovery failed", "error", err)
		}
		return 0
	}
	var removed uint32
	for _, tree := range pending {
		if ctx.Err() != nil {
			return removed
		}
		if node.recoverPendingManagedWorktree(ctx, tree) {
			removed++
		}
	}
	var unused []protocol.Worktree
	err = node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		var err error
		unused, err = store.ReadUnusedManagedWorktrees(ctx, db)
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("managed worktree sweep failed", "error", err)
		}
		return removed
	}
	for _, tree := range unused {
		if ctx.Err() != nil {
			break
		}
		if node.removeUnusedWorktreeAt(ctx, tree) {
			removed++
		}
	}
	return removed
}

// sweepSessionWorkspaces removes the private workspaces of removed sessions
// and unused managed project worktrees that an earlier process left behind.
func (node *Node) sweepSessionWorkspaces() {
	if entries, err := os.ReadDir(filepath.Dir(core.SessionWorkspace(node.profile.Ownership.Path, protocol.SessionID{}))); err == nil {
		sessions := []protocol.SessionID{}
		for _, entry := range entries {
			if session, err := protocol.ParseSessionID(entry.Name()); err == nil && entry.IsDir() {
				sessions = append(sessions, session)
			}
		}
		if len(sessions) > 0 {
			go node.removeSessionWorkspaces(sessions)
		}
	}
	if node.git != nil && node.begin() == nil {
		go func() {
			defer node.work.Done()
			node.sweepUnusedManagedWorktrees(node.ctx)
		}()
	}
}
