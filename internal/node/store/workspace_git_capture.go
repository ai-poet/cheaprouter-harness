package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// CheckoutIdentity identifies a linked checkout, not its mutable branch or
// contents. A new checkout can occupy the same path in the same repository.
type CheckoutIdentity struct {
	Project    string           `json:"project"`
	Path       string           `json:"path"`
	Common     string           `json:"common"`
	GitDir     string           `json:"git_dir"`
	Repository core.DirectoryID `json:"repository"`
	Parent     core.DirectoryID `json:"parent"`
	Directory  core.DirectoryID `json:"directory"`
	Admin      core.DirectoryID `json:"admin"`
}

func checkoutKey(id protocol.WorktreeID) string {
	return "sailry.worktree.checkout." + id.String()
}

func recordCheckout(ctx context.Context, db *sql.Conn, id protocol.WorktreeID, checkout CheckoutIdentity) error {
	body, err := encode(checkout)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT INTO agent_state(owner,key,body) VALUES('node',?1,?2)", checkoutKey(id), body)
	return err
}

func (capture *WorkspaceGitCapture) decodeCheckout(body []byte) error {
	var checkout CheckoutIdentity
	var empty core.DirectoryID
	if err := json.Unmarshal(body, &checkout); err != nil || checkout.Path != capture.Worktree.Path || checkout.Project != capture.Project.Path ||
		!filepath.IsAbs(checkout.Common) || !filepath.IsAbs(checkout.GitDir) || checkout.GitDir == checkout.Common ||
		checkout.Repository == empty || checkout.Parent == empty || checkout.Directory == empty || checkout.Admin == empty {
		return fault(protocol.ErrorCodeConflict, "worktree checkout identity is missing or inconsistent")
	}
	capture.Checkout = &checkout
	return nil
}

// WorkspaceGitCapture contains only durable resource identity. Filesystem and
// Git observations belong to the service after leaving the writer transaction.
type WorkspaceGitCapture struct {
	Worktree protocol.Worktree
	Project  protocol.Project
	Checkout *CheckoutIdentity
}

func ReadWorkspaceGitCapture(ctx context.Context, db *sql.Conn, id protocol.WorktreeID) (WorkspaceGitCapture, error) {
	result := WorkspaceGitCapture{}
	var projectID string
	var appearance []byte
	err := db.QueryRowContext(ctx, "SELECT w.id,w.project,w.path,w.main,p.name,p.path,p.appearance FROM worktrees w JOIN projects p ON p.id=w.project WHERE w.id=?1 AND w.id NOT IN (SELECT worktree FROM removed_worktrees) AND p.id NOT IN (SELECT project FROM removed_projects)", id.String()).Scan(new(string), &projectID, &result.Worktree.Path, &result.Worktree.Main, &result.Project.Name, &result.Project.Path, &appearance)
	if errors.Is(err, sql.ErrNoRows) {
		return result, fault(protocol.ErrorCodeNotFound, "worktree does not exist on this Node")
	}
	if err != nil {
		return result, err
	}
	result.Worktree.ID = id
	result.Project.ID, err = protocol.ParseProjectID(projectID)
	if err != nil {
		return result, err
	}
	result.Worktree.Project = &result.Project.ID
	if err := decodeWorkspaceAppearance(appearance, &result.Project.Appearance); err != nil {
		return result, err
	}
	return result, nil
}
func PrepareWorkspaceWorktreeRemoval(ctx context.Context, db *sql.Conn, id protocol.WorktreeID) (WorkspaceGitCapture, error) {
	value, err := ReadWorkspaceGitCapture(ctx, db, id)
	if err != nil {
		return value, err
	}
	if value.Worktree.Main {
		return value, fault(protocol.ErrorCodeConflict, "cannot remove the main worktree")
	}
	var busy bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agent_runs a JOIN turns t ON t.id=a.turn JOIN session_revisions r ON r.session=t.session AND r.revision=t.revision WHERE r.worktree=?1 AND json_extract(a.body,'$.status') IN ('queued','running','stopping')) OR EXISTS(SELECT 1 FROM terminals WHERE worktree=?1 AND coalesce(json_extract(body,'$.status.kind'),json_extract(body,'$.status'),'')!='closed')", id.String()).Scan(&busy)
	if err != nil {
		return value, err
	}
	if busy {
		return value, fault(protocol.ErrorCodeBusy, "worktree has active or queued resources")
	}
	var body []byte
	err = db.QueryRowContext(ctx, "SELECT body FROM agent_state WHERE owner='node' AND key=?1", checkoutKey(id)).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		// Today's occupant cannot establish which checkout was registered.
		return value, fault(protocol.ErrorCodeConflict, "cannot remove worktree without a registered checkout identity")
	}
	if err != nil {
		return value, err
	}
	err = value.decodeCheckout(body)
	return value, err
}

// PreparePendingWorktreeRemoval validates a previously marked managed worktree
// removal during startup or sweep recovery.
func PreparePendingWorktreeRemoval(ctx context.Context, db *sql.Conn, id protocol.WorktreeID) (WorkspaceGitCapture, bool, error) {
	var body, registered []byte
	var inRemoved bool
	err := db.QueryRowContext(ctx, `SELECT body, EXISTS(SELECT 1 FROM removed_worktrees WHERE worktree=?2),
		(SELECT body FROM agent_state WHERE owner='node' AND key=?3)
		FROM agent_state WHERE owner='node' AND key=?1`, pendingRemovedWorktreeKey(id), id.String(), checkoutKey(id)).Scan(&body, &inRemoved, &registered)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceGitCapture{}, false, nil
	}
	if err != nil {
		return WorkspaceGitCapture{}, false, err
	}
	if !inRemoved {
		return WorkspaceGitCapture{}, true, fault(protocol.ErrorCodeConflict, "pending worktree removal lost its reservation")
	}
	result := WorkspaceGitCapture{}
	var projectID string
	var appearance []byte
	err = db.QueryRowContext(ctx, "SELECT w.id,w.project,w.path,w.main,p.name,p.path,p.appearance FROM worktrees w JOIN projects p ON p.id=w.project WHERE w.id=?1 AND p.id NOT IN (SELECT project FROM removed_projects)", id.String()).Scan(new(string), &projectID, &result.Worktree.Path, &result.Worktree.Main, &result.Project.Name, &result.Project.Path, &appearance)
	if errors.Is(err, sql.ErrNoRows) {
		return result, true, fault(protocol.ErrorCodeNotFound, "worktree does not exist on this Node")
	}
	if err != nil {
		return result, true, err
	}
	result.Worktree.ID = id
	result.Project.ID, err = protocol.ParseProjectID(projectID)
	if err != nil {
		return result, true, err
	}
	result.Worktree.Project = &result.Project.ID
	if err := decodeWorkspaceAppearance(appearance, &result.Project.Appearance); err != nil {
		return result, true, err
	}
	if result.Worktree.Main {
		return result, true, fault(protocol.ErrorCodeConflict, "cannot remove the main worktree")
	}
	var unused bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM worktrees w WHERE w.id=?1 AND "+unusedManagedWorktreeRefs+")", id.String()).Scan(&unused); err != nil {
		return result, true, err
	}
	if !unused {
		return result, true, fault(protocol.ErrorCodeBusy, "worktree has active or retained references")
	}
	// An older sweep could have reserved the current occupant without a
	// registration identity. Such a reservation is not proof of ownership.
	if !bytes.Equal(body, registered) {
		return result, true, fault(protocol.ErrorCodeConflict, "worktree reservation does not match the registered checkout identity")
	}
	err = result.decodeCheckout(body)
	return result, true, err
}
