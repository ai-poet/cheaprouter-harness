package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const pendingRemovedWorktreePrefix = "sailry.worktree.removing."

func pendingRemovedWorktreeKey(id protocol.WorktreeID) string {
	return pendingRemovedWorktreePrefix + id.String()
}

// SessionLeftover is the worktree a removed session leaves without a user.
type SessionLeftover struct {
	Session  protocol.SessionID
	Worktree protocol.Worktree
}

// ReadSessionLeftovers reports, for each of sessions that is removed, the
// worktrees it used, now or in an earlier revision, that no remaining session
// uses or used. A main worktree and one whose removal is already finished are
// never a leftover; one still marked pending removal remains visible so
// overlapping cleanups serialize on its path lock.
func ReadSessionLeftovers(ctx context.Context, db *sql.Conn, sessions []protocol.SessionID) ([]SessionLeftover, error) {
	values := []SessionLeftover{}
	for _, session := range sessions {
		rows, err := db.QueryContext(ctx, `SELECT w.id,w.project,w.path FROM worktrees w
 WHERE w.main=0
 AND (w.id NOT IN (SELECT worktree FROM removed_worktrees)
      OR EXISTS(SELECT 1 FROM agent_state WHERE owner='node' AND key=?2||w.id))
 AND EXISTS(SELECT 1 FROM sessions WHERE id=?1 AND state='removed')
 AND (w.id=(SELECT worktree FROM sessions WHERE id=?1) OR w.id IN (SELECT worktree FROM session_revisions WHERE session=?1))
 AND NOT EXISTS(SELECT 1 FROM sessions o WHERE o.state!='removed' AND (o.worktree=w.id
 OR EXISTS(SELECT 1 FROM session_revisions r WHERE r.session=o.id AND r.worktree=w.id)))
 AND NOT EXISTS(SELECT 1 FROM terminals t WHERE t.worktree=w.id)`, session.String(), pendingRemovedWorktreePrefix)
		if err != nil {
			return nil, err
		}
		values, err = appendScannedWorktreeLeftovers(rows, session, values)
		if err != nil {
			return nil, err
		}
	}
	return values, nil
}

func appendScannedWorktreeLeftovers(rows *sql.Rows, session protocol.SessionID, values []SessionLeftover) ([]SessionLeftover, error) {
	for rows.Next() {
		value := SessionLeftover{Session: session}
		var id string
		var project sql.NullString
		if err := rows.Scan(&id, &project, &value.Worktree.Path); err != nil {
			rows.Close()
			return nil, err
		}
		var err error
		if value.Worktree.ID, err = protocol.ParseWorktreeID(id); err != nil {
			rows.Close()
			return nil, err
		}
		if project.Valid {
			owner, err := protocol.ParseProjectID(project.String)
			if err != nil {
				rows.Close()
				return nil, err
			}
			value.Worktree.Project = &owner
		}
		values = append(values, value)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return values, nil
}

const unusedManagedWorktreeRefs = `w.main=0 AND w.project IS NOT NULL
AND NOT EXISTS(SELECT 1 FROM removed_projects rp WHERE rp.project=w.project)
AND NOT EXISTS(SELECT 1 FROM sessions o WHERE o.state!='removed' AND (o.worktree=w.id
OR EXISTS(SELECT 1 FROM session_revisions r WHERE r.session=o.id AND r.worktree=w.id)))
AND NOT EXISTS(SELECT 1 FROM terminals t WHERE t.worktree=w.id)
AND NOT EXISTS(SELECT 1 FROM agent_runs a JOIN turns t ON t.id=a.turn JOIN session_revisions r ON r.session=t.session AND r.revision=t.revision WHERE r.worktree=w.id AND json_extract(a.body,'$.status') IN ('queued','running','stopping'))`

const unusedManagedWorktree = unusedManagedWorktreeRefs + `
AND w.id NOT IN (SELECT worktree FROM removed_worktrees)`

// ManagedWorktreeUnused rechecks a cleanup candidate under the writer. A
// session or terminal can bind the checkout while the sweep is waiting for its path lock.
func ManagedWorktreeUnused(ctx context.Context, db *sql.Conn, tree protocol.Worktree) (bool, error) {
	var unused bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worktrees w WHERE w.id=?1 AND w.path=?2 AND `+unusedManagedWorktree+")", tree.ID.String(), tree.Path).Scan(&unused)
	return unused, err
}

// BeginManagedWorktreeRemoval atomically rechecks that tree has no remaining
// session, terminal or active run references and persists an exclusive removal
// marker so new bindings exclude it while Git runs outside the writer.
func BeginManagedWorktreeRemoval(ctx context.Context, db *sql.Conn, tree protocol.Worktree) (bool, error) {
	unused, err := ManagedWorktreeUnused(ctx, db, tree)
	if err != nil || !unused {
		return false, err
	}
	result, err := db.ExecContext(ctx, "INSERT INTO removed_worktrees(worktree) SELECT id FROM worktrees WHERE id=?1 AND main=0 AND id NOT IN (SELECT worktree FROM removed_worktrees)", tree.ID.String())
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO agent_state(owner,key,body) VALUES('node',?1,'1') ON CONFLICT(owner,key) DO UPDATE SET body='1'", pendingRemovedWorktreeKey(tree.ID)); err != nil {
		return false, err
	}
	return true, nil
}

// AbortManagedWorktreeRemoval releases a pending removal marker when external
// Git checks or removal refuse the target, restoring its active registration.
func AbortManagedWorktreeRemoval(ctx context.Context, db *sql.Conn, id protocol.WorktreeID) error {
	result, err := db.ExecContext(ctx, "DELETE FROM agent_state WHERE owner='node' AND key=?1", pendingRemovedWorktreeKey(id))
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	_, err = db.ExecContext(ctx, "DELETE FROM removed_worktrees WHERE worktree=?1", id.String())
	return err
}

// ClearPendingManagedWorktreeMarker drops only the pending marker while
// leaving removed_worktrees untouched when a non-recoverable pending record's
// directory is already absent.
func ClearPendingManagedWorktreeMarker(ctx context.Context, db *sql.Conn, id protocol.WorktreeID) error {
	_, err := db.ExecContext(ctx, "DELETE FROM agent_state WHERE owner='node' AND key=?1", pendingRemovedWorktreeKey(id))
	return err
}

// CompleteManagedWorktreeRemoval atomically removes the temporary exclusive
// marker and records permanent worktree removal via FinishRemovedWorktree.
func CompleteManagedWorktreeRemoval(ctx context.Context, db *sql.Conn, id protocol.WorktreeID) ([]protocol.Event, error) {
	result, err := db.ExecContext(ctx, "DELETE FROM agent_state WHERE owner='node' AND key=?1", pendingRemovedWorktreeKey(id))
	if err != nil {
		return nil, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if count != 1 {
		return nil, fault(protocol.ErrorCodeConflict, "worktree removal state changed")
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM removed_worktrees WHERE worktree=?1", id.String()); err != nil {
		return nil, err
	}
	return FinishRemovedWorktree(ctx, db, id)
}

// ReadPendingManagedWorktreeRemovals returns worktrees marked for removal
// whose final registration transaction did not complete.
func ReadPendingManagedWorktreeRemovals(ctx context.Context, db *sql.Conn) ([]protocol.Worktree, error) {
	rows, err := db.QueryContext(ctx, `SELECT w.id,w.project,w.path FROM worktrees w
 WHERE EXISTS(SELECT 1 FROM agent_state WHERE owner='node' AND key=?1||w.id)`, pendingRemovedWorktreePrefix)
	if err != nil {
		return nil, err
	}
	return scanManagedWorktrees(rows)
}

// ReadUnusedManagedWorktrees returns non-main project worktrees whose removal
// has not been recorded and that no non-removed session, terminal or active run
// references.
func ReadUnusedManagedWorktrees(ctx context.Context, db *sql.Conn) ([]protocol.Worktree, error) {
	rows, err := db.QueryContext(ctx, `SELECT w.id,w.project,w.path FROM worktrees w WHERE `+unusedManagedWorktree)
	if err != nil {
		return nil, err
	}
	return scanManagedWorktrees(rows)
}

func scanManagedWorktrees(rows *sql.Rows) ([]protocol.Worktree, error) {
	var values []protocol.Worktree
	for rows.Next() {
		var tree protocol.Worktree
		var id string
		var project sql.NullString
		if err := rows.Scan(&id, &project, &tree.Path); err != nil {
			rows.Close()
			return nil, err
		}
		var err error
		if tree.ID, err = protocol.ParseWorktreeID(id); err != nil {
			rows.Close()
			return nil, err
		}
		if project.Valid {
			owner, err := protocol.ParseProjectID(project.String)
			if err != nil {
				rows.Close()
				return nil, err
			}
			tree.Project = &owner
		}
		values = append(values, tree)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return values, nil
}
