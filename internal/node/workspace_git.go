package node

import (
	"context"
	"database/sql"
	"path/filepath"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func (node *Node) workspaceGitEffect(ctx context.Context, request protocol.Request, root string, effect *workspaceCompletion) (protocol.Output, error) {
	command := request.Command
	switch input := command.Data.(type) {
	case *protocol.CommandApplyGitHunkPayload:
		return node.applyManualGitHunk(ctx, root, *input)
	case *protocol.CommandCreateWorktreePayload:
		var trees []protocol.Worktree
		err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error { var err error; trees, err = store.ReadWorktrees(ctx, db); return err })
		if err != nil {
			return protocol.Output{}, err
		}
		for _, tree := range trees {
			if tree.Project != nil && *tree.Project == input.Project && tree.Main {
				root = tree.Path
				break
			}
		}
		if root == "" {
			return protocol.Output{}, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "project main worktree is unavailable"}
		}
		root, err = node.boundedProjectPath(root)
		if err != nil {
			return protocol.Output{}, err
		}
		path, err := node.git.CreateWorktreeChecked(ctx, root, input.Path, input.Branch, input.Commit, func(target string) error {
			if _, err := node.boundedProjectFile(target); err != nil {
				return err
			}
			return node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
				return store.CheckWorktreeCreation(ctx, db, target)
			})
		})
		if err != nil {
			return protocol.Output{}, err
		}
		return node.registerWorkspaceWorktree(ctx, root, protocol.Worktree{ID: protocol.NewWorktreeID(), Project: &input.Project, Path: path}, false, effect)
	case *protocol.CommandCreateManagedWorktreePayload:
		var capture store.WorkspaceGitCapture
		err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
			var err error
			capture, err = store.ReadWorkspaceGitCapture(ctx, db, input.Source)
			return err
		})
		if err != nil {
			return protocol.Output{}, err
		}
		if capture.Project.ID != input.Project {
			return protocol.Output{}, &protocol.Fault{Code: protocol.ErrorCodeWrongTarget, Message: "source worktree belongs to another project"}
		}
		id := protocol.NewWorktreeID()
		main, err := node.boundedProjectPath(capture.Project.Path)
		if err != nil {
			return protocol.Output{}, err
		}
		if _, err := node.boundedProjectFile(filepath.Join(core.Worktrees(main), id.String())); err != nil {
			return protocol.Output{}, err
		}
		path, err := node.git.CreateManagedWorktree(ctx, root, main, id, *input)
		if err != nil {
			return protocol.Output{}, err
		}
		return node.registerWorkspaceWorktree(ctx, main, protocol.Worktree{ID: id, Project: &input.Project, Path: path}, false, effect)
	case *protocol.CommandRemoveWorktreePayload:
		var capture store.WorkspaceGitCapture
		err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
			var err error
			capture, err = store.PrepareWorkspaceWorktreeRemoval(ctx, db, input.Worktree)
			return err
		})
		if err != nil {
			return protocol.Output{}, err
		}
		if node.activeWorkspaceCommands(ctx, input.Worktree) {
			return protocol.Output{}, &protocol.Fault{Code: protocol.ErrorCodeBusy, Message: "worktree has active commands"}
		}
		checkout, err := node.inspectCheckout(ctx, capture.Project.Path, capture.Worktree.Path, capture.Checkout)
		if err != nil {
			return protocol.Output{}, err
		}
		if checkout == nil {
			return protocol.Output{}, checkoutChanged()
		}
		if err = node.removeVerifiedCheckout(ctx, *checkout, input.ExpectedHead, input.ExpectedBranch); err != nil {
			return protocol.Output{}, err
		}
		if remaining, err := node.inspectCheckout(ctx, capture.Project.Path, capture.Worktree.Path, checkout); err != nil || remaining != nil {
			return protocol.Output{}, unrecordedEffect()
		}
		node.watches.remove(capture.Worktree.Path)
		effect.after = func() {
			node.removeCodeIndexes(input.Worktree)
			// The pass removes the knowledge collections of the worktree.
			node.knowledge.Refresh()
		}
		effect.external = true
		effect.commit = func(ctx context.Context, db *sql.Conn, out protocol.Output) (protocol.Output, []protocol.Event, error) {
			changes, err := store.FinishRemovedWorktree(ctx, db, input.Worktree)
			return out, changes, err
		}
		return protocol.Output{Kind: "worktree_removed", Data: protocol.OutputWorktreeRemovedPayload{ID: input.Worktree}}, nil

	default:
		node.watches.changed(root, nil)
		defer node.watches.changed(root, nil)
		return node.git.Execute(ctx, root, command)
	}
}
func (node *Node) registerWorkspaceWorktree(ctx context.Context, project string, value protocol.Worktree, adopt bool, effect *workspaceCompletion) (protocol.Output, error) {
	checkout, err := node.captureCheckout(ctx, project, value.Path)
	if err != nil {
		return protocol.Output{}, unrecordedEffect()
	}
	effect.external = true
	effect.commit = func(ctx context.Context, db *sql.Conn, out protocol.Output) (protocol.Output, []protocol.Event, error) {
		value, changes, err := store.RegisterCreatedWorktree(ctx, db, value, *checkout, adopt)
		return protocol.Output{Kind: "worktree", Data: value}, changes, err
	}
	return protocol.Output{Kind: "worktree", Data: value}, nil
}
