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
	return node.cleanupManagedWorktree(ctx, tree, false)
}

func (node *Node) recoverPendingManagedWorktree(ctx context.Context, tree protocol.Worktree) bool {
	return node.cleanupManagedWorktree(ctx, tree, true)
}

func checkoutChanged() error {
	return &protocol.Fault{Code: protocol.ErrorCodeConflict, Message: "worktree checkout identity changed"}
}

func (node *Node) captureCheckout(ctx context.Context, project, path string) (*store.CheckoutIdentity, error) {
	checkout, err := node.inspectCheckout(ctx, project, path, nil)
	if err == nil && checkout == nil {
		return nil, checkoutChanged()
	}
	return checkout, err
}

// A missing leaf proves removal only below the same parent in the same
// repository. Neither a broken link nor an inaccessible parent is absence.
func (node *Node) inspectCheckout(ctx context.Context, project, path string, expected *store.CheckoutIdentity) (*store.CheckoutIdentity, error) {
	if err := node.verifyRegisteredDirectory(project); err != nil {
		return nil, err
	}
	if err := node.verifyRegisteredDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	current := store.CheckoutIdentity{Project: project, Path: path}
	var err error
	if current.Common, err = gitCommon(project); err != nil {
		return nil, err
	}
	if current.Repository, err = core.DirectoryIdentity(current.Common); err != nil {
		return nil, err
	}
	if current.Parent, err = core.DirectoryIdentity(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if expected != nil && (expected.Project != project || expected.Path != path || expected.Common != current.Common ||
		expected.Repository != current.Repository || expected.Parent != current.Parent) {
		return nil, checkoutChanged()
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, checkoutChanged()
	}
	if err := node.verifyRegisteredDirectory(path); err != nil {
		return nil, err
	}
	if current.Directory, err = core.DirectoryIdentity(path); err != nil {
		return nil, err
	}
	if err := verifyGitMembership(ctx, project, path); err != nil {
		return nil, err
	}
	dir, err := resolveGitDir(path)
	if err != nil {
		return nil, err
	}
	if current.GitDir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	if current.GitDir == current.Common {
		return nil, checkoutChanged()
	}
	if current.Admin, err = core.DirectoryIdentity(current.GitDir); err != nil {
		return nil, err
	}
	if expected != nil && *expected != current {
		return nil, checkoutChanged()
	}
	return &current, nil
}

func (node *Node) cleanupManagedWorktree(ctx context.Context, tree protocol.Worktree, pending bool) bool {
	if node.git == nil {
		return false
	}
	// The path lock orders workspace effects through the final commit. The
	// reservation excludes new bindings without holding publication over Git.
	release := node.locks.change(tree.Path)
	defer release()
	if node.keptWorktrees.contains(tree.ID, time.Now()) {
		return false
	}
	var capture store.WorkspaceGitCapture
	var reserved bool
	err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		var err error
		if pending {
			capture, reserved, err = store.PreparePendingWorktreeRemoval(ctx, db, tree.ID)
		} else {
			capture, err = store.PrepareWorkspaceWorktreeRemoval(ctx, db, tree.ID)
		}
		return err
	})
	skip := func(reason error) bool {
		if ctx.Err() == nil {
			slog.Warn("managed worktree cleanup skipped", "worktree", tree.ID.String(), "error", reason)
		}
		return false
	}
	if err != nil {
		return skip(err)
	}
	if pending && !reserved {
		return false
	}
	if capture.Worktree.Path != tree.Path || tree.Project == nil || *tree.Project != capture.Project.ID {
		return skip(errors.New("worktree registration changed"))
	}
	managed := tree.Path == filepath.Join(core.Worktrees(capture.Project.Path), tree.ID.String())
	if !managed && !pending {
		return false
	}
	if node.activeWorkspaceCommands(ctx, tree.ID) {
		return skip(errors.New("worktree may have active commands"))
	}
	before, err := node.inspectCheckout(ctx, capture.Project.Path, tree.Path, capture.Checkout)
	if err != nil {
		return skip(err)
	}
	if !managed {
		// Never remove an external checkout. A valid existing registration
		// can be restored, but its disappearance is not ours to finalize.
		if before == nil {
			return skip(errors.New("non-managed worktree is missing"))
		}
		return node.settleWorktreeRemoval(ctx, capture, false)
	}
	if !pending {
		if before == nil {
			return false
		}
		unlock := node.agent.LockPublication()
		err = node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error {
			var err error
			reserved, err = store.BeginManagedWorktreeRemoval(ctx, db, tree, *capture.Checkout)
			return err
		})
		unlock()
		if err != nil || !reserved {
			return false
		}
	}
	if before != nil {
		removeErr := node.removeUnusedCheckout(ctx, *before)
		after, err := node.inspectCheckout(ctx, capture.Project.Path, tree.Path, capture.Checkout)
		if err != nil {
			return skip(err)
		}
		if after != nil {
			if removeErr == nil {
				return skip(errors.New("worktree changed during removal"))
			}
			until := node.keptWorktrees.remember(tree.ID, time.Now())
			slog.Info("managed worktree kept", "worktree", tree.ID.String(), "reason", removeErr, "auto_cleanup_not_before", until)
			return node.settleWorktreeRemoval(ctx, capture, false)
		}
	}
	return node.settleWorktreeRemoval(ctx, capture, true)
}

func (node *Node) removeUnusedCheckout(ctx context.Context, checkout store.CheckoutIdentity) error {
	status, err := node.git.Status(ctx, checkout.Path)
	if err != nil {
		return err
	}
	if status.Head == nil || status.Branch == nil {
		return errors.New("worktree has no branch or HEAD")
	}
	return node.removeVerifiedCheckout(ctx, checkout, *status.Head, *status.Branch)
}

func (node *Node) removeVerifiedCheckout(ctx context.Context, checkout store.CheckoutIdentity, head, branch string) error {
	return node.git.RemoveWorktreeChecked(ctx, checkout.Path, head, branch, func(main string) error {
		// The project itself can be linked. Git runs removal from its main
		// checkout, which must share the project's recorded repository.
		if main != checkout.Project {
			common, err := gitCommon(main)
			if err != nil || common != checkout.Common {
				return checkoutChanged()
			}
		}
		current, err := node.inspectCheckout(ctx, checkout.Project, checkout.Path, &checkout)
		if err != nil {
			return err
		}
		if current == nil {
			return checkoutChanged()
		}
		node.transfers.Remove(checkout.Path)
		return nil
	})
}

func (node *Node) settleWorktreeRemoval(ctx context.Context, capture store.WorkspaceGitCapture, removed bool) bool {
	tree := capture.Worktree
	unlock := node.agent.LockPublication()
	err := node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error {
		var changes []protocol.Event
		var err error
		if removed {
			changes, err = store.CompleteManagedWorktreeRemoval(ctx, db, tree.ID, *capture.Checkout)
			if err == nil {
				err = node.keptWorktrees.runBeforeComplete(tree.ID)
			}
		} else {
			changes, err = store.AbortManagedWorktreeRemoval(ctx, db, tree, *capture.Checkout)
		}
		if err == nil {
			_, err = store.RecordEvents(ctx, db, node.ID(), changes)
		}
		return err
	})
	unlock()
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("worktree cleanup outcome was not recorded", "worktree", tree.ID.String(), "error", err)
		}
		return false
	}
	node.publish()
	if removed {
		node.watches.remove(tree.Path)
		node.removeCodeIndexes(tree.ID)
	}
	return removed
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
