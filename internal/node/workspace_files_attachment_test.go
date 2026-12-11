package node

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/core"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func hasFaultCode(err error, code protocol.ErrorCode) bool {
	var fault *protocol.Fault
	return errors.As(err, &fault) && fault.Code == code
}

func TestInspectWorkspaceFilesAttachmentUsesCapturedTurnAndRejectsMismatch(t *testing.T) {
	t.Parallel()
	n := nodeFixture(t)
	attID := protocol.NewAttachmentID()
	turnID := protocol.NewTurnID()
	otherTurnID := protocol.NewTurnID()
	req := protocol.Request{
		Command: protocol.Command{
			Kind: "read_office",
			Data: &protocol.CommandReadOfficePayload{
				Worktree: protocol.NewWorktreeID(),
				Options: protocol.OfficeRead{
					Source: protocol.OfficeSource{
						Kind: "attachment",
						Data: attID,
					},
				},
			},
		},
	}

	// Without plugin scope AND without capturedTurn: must fail with permission_denied.
	_, err := n.inspectWorkspaceFiles(context.Background(), req, "", core.ManualFiles, nil)
	if !hasFaultCode(err, protocol.ErrorCodePermissionDenied) || !strings.Contains(err.Error(), "attachment inspection requires a captured turn") {
		t.Fatalf("expected missing captured turn fault, got %v", err)
	}

	// Mismatched capturedTurn and Plugin.Turn: must reject with permission_denied.
	mismatchReq := req
	mismatchReq.Plugin = &protocol.PluginContext{Turn: &otherTurnID}
	_, err = n.inspectWorkspaceFiles(context.Background(), mismatchReq, "", core.ManualFiles, &turnID)
	if !hasFaultCode(err, protocol.ErrorCodePermissionDenied) || !strings.Contains(err.Error(), "attachment inspection turn mismatch") {
		t.Fatalf("expected turn mismatch fault, got %v", err)
	}

	// With native capturedTurn (request.Plugin == nil): must pass the captured-turn gate
	// and proceed to ResolveTurnAttachment (returning not_found for unknown attachment ID).
	_, err = n.inspectWorkspaceFiles(context.Background(), req, "", core.ManualFiles, &turnID)
	if !hasFaultCode(err, protocol.ErrorCodeNotFound) {
		t.Fatalf("expected not_found from ResolveTurnAttachment, got %v", err)
	}
}
