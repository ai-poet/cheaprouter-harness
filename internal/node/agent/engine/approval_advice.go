package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/logging"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const (
	approvalAdviceTimeout = 15 * time.Second
	approvalAdviceBytes   = 1024
	approvalAdviceSystem  = `Assess this pending command's general risk. You have no conversation, project files, or proof of user intent. You cannot authorize or execute anything. The human still decides.
Return only JSON: {"decision":"approve"|"deny"|"abstain","reason":"one short sentence"}.
Recommend approve only for routine, bounded operations, deny for clearly risky operations, and abstain if the missing context matters. Never claim the user granted permission.`
)

type approvalReviewer struct {
	binding   model.Binding
	transport fantasy.LanguageModel
}

type approvalReviewKey struct {
	session protocol.SessionID
	turn    protocol.TurnID
	id      protocol.ApprovalID
}

type approvalReview struct {
	Decision string
	Reason   string
}

type approvalAdviser struct {
	mu      sync.Mutex
	changed chan struct{}
	pending map[approvalReviewKey]*approvalReview
}

func (a *approvalAdviser) signalLocked() {
	close(a.changed)
	a.changed = make(chan struct{})
}

// ApprovalAdvice is a process-local view. It has no storage or wire representation.
func (r *Runtime) ApprovalAdvice(session protocol.SessionID, turn protocol.TurnID, id protocol.ApprovalID) (string, string) {
	if a := r.approvalAdvice; a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		if review := a.pending[approvalReviewKey{session, turn, id}]; review != nil {
			return review.Decision, review.Reason
		}
	}
	return "", ""
}

func (r *Runtime) ApprovalAdviceChanged() <-chan struct{} {
	if a := r.approvalAdvice; a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.changed
	}
	return nil
}

func (r *Runtime) startApprovalReview(x *execution, approval protocol.ConversationApproval, call canonical.ToolRequest, tool *Tool) context.CancelFunc {
	a := r.approvalAdvice
	if a == nil || x.approvalReviewer.transport == nil || x.ctx.Err() != nil ||
		approval.State != protocol.ConversationApprovalStatePending ||
		x.inv.Session.Delegation != nil || x.inv.Assistant != nil || x.inv.Run.Module != "" ||
		!tool.NativeQueue || tool.Binding == nil || tool.Binding.Module != "" ||
		tool.Binding.Operation == nil || *tool.Binding.Operation != protocol.ToolOperationRunCommand {
		return nil
	}
	input := reviewableCommand(call.Arguments)
	if input == "" {
		return nil
	}
	// The actual captured access can differ from the requested access.
	if approval.Access != nil {
		switch *approval.Access {
		case protocol.ProcessAccessWorkspace:
			input += "\nAccess: workspace"
		case protocol.ProcessAccessUnrestricted:
			input += "\nAccess: unrestricted"
		default:
			return nil
		}
	} else {
		return nil
	}
	ctx, cancel := context.WithTimeout(x.ctx, approvalAdviceTimeout)
	key := approvalReviewKey{approval.Session, approval.Turn, approval.ID}
	reviewer := x.approvalReviewer
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		defer cancel()
		defer func() {
			if rec := recover(); rec != nil {
				logging.Emit(slog.LevelError, slog.String("area", "agent"), slog.String("operation", "approval_advice_review"), slog.String("phase", logging.Failed),
					slog.String("session", approval.Session.String()), slog.String("turn", approval.Turn.String()), slog.String("exception", fmt.Sprintf("panic: %v", rec)))
			}
		}()
		// Do not start an auxiliary request if the human has already answered.
		if !r.approvalStillPending(ctx, key) {
			return
		}
		review, ok := r.reviewApproval(ctx, reviewer, approval.Turn, input)
		if !ok {
			return
		}
		unlock := r.LockPublication()
		defer unlock()
		if !r.approvalStillPending(ctx, key) {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if ctx.Err() == nil {
			a.pending[key] = &review
			a.signalLocked()
		}
	}()
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		cancel()
		if _, present := a.pending[key]; present {
			delete(a.pending, key)
			a.signalLocked()
		}
	}
}

func (r *Runtime) approvalStillPending(ctx context.Context, key approvalReviewKey) bool {
	return r.db.Read(ctx, func(db *sql.Conn) error {
		value, err := store.ReadApproval(ctx, db, key.id)
		if err != nil {
			return err
		}
		if value.State != protocol.ConversationApprovalStatePending || value.Session != key.session || value.Turn != key.turn {
			return context.Canceled
		}
		run, err := store.ReadAgentRun(ctx, db, key.turn)
		if err != nil {
			return err
		}
		if run.Status != protocol.ConversationStatusRunning {
			return context.Canceled
		}
		return nil
	}) == nil && ctx.Err() == nil
}

// Do not try to recognize every way a command can carry a secret. Only fixed
// literals qualify. Free-form arguments, descriptions, paths and environment
// values stay in the original approval, even when only some fields look safe.
func reviewableCommand(raw json.RawMessage) string {
	fields := approvalAdviceObject(raw)
	var command string
	for field, v := range fields {
		switch field {
		case "command":
			command, _ = v.(string)
		case "access":
			if v != nil && v != "workspace" && v != "unrestricted" {
				return ""
			}
		case "background", "follow_up", "service", "pty":
			if v != false {
				return ""
			}
		default:
			return ""
		}
	}
	switch command {
	case "git status", "git status --short", "git diff", "git diff --stat",
		"go test", "go test ./...", "go vet ./...", "cargo check", "cargo test",
		"npm test", "npm run build", "git push":
		return "Command: " + command
	}
	return ""
}

func approvalAdviceObject(raw []byte) map[string]any {
	if len(raw) > approvalAdviceBytes || !utf8.Valid(raw) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil
	}
	fields := make(map[string]any)
	for d.More() {
		token, err := d.Token()
		field, ok := token.(string)
		if _, seen := fields[field]; err != nil || !ok || seen {
			return nil
		}
		var v any
		if d.Decode(&v) != nil {
			return nil
		}
		fields[field] = v
	}
	if _, err := d.Token(); err != nil || d.Decode(new(any)) != io.EOF {
		return nil
	}
	return fields
}

func (r *Runtime) reviewApproval(ctx context.Context, reviewer approvalReviewer, turn protocol.TurnID, input string) (approvalReview, bool) {
	binding, output := model.ForSuggestions(reviewer.binding, 256)
	record := canonical.NewRecord(turn, "message", canonical.NewMessage(canonical.User, canonical.Text(0, input)), r.clock.Now())
	call, err := model.BuildCall(binding, model.Request{System: approvalAdviceSystem, Records: []canonical.Record{record}, MaxOutputTokens: &output})
	if err != nil || ctx.Err() != nil {
		return approvalReview{}, false
	}
	// The active turn already established the stateless transport. Do not
	// renew credentials, retry a failed precheck or attach a request observer.
	stream, err := reviewer.transport.Stream(model.WithRequestObserver(ctx, nil), call)
	if err != nil || stream == nil {
		return approvalReview{}, false
	}
	var raw strings.Builder
	finished := false
	for part := range stream {
		switch part.Type {
		case fantasy.StreamPartTypeError, fantasy.StreamPartTypeToolInputStart, fantasy.StreamPartTypeToolInputDelta, fantasy.StreamPartTypeToolInputEnd, fantasy.StreamPartTypeToolCall:
			return approvalReview{}, false
		case fantasy.StreamPartTypeTextDelta:
			if finished || len(part.Delta) > approvalAdviceBytes-raw.Len() {
				return approvalReview{}, false
			}
			raw.WriteString(part.Delta)
		case fantasy.StreamPartTypeFinish:
			finished = part.FinishReason == fantasy.FinishReasonStop
		}
	}
	if !finished || ctx.Err() != nil {
		return approvalReview{}, false
	}
	return parseApprovalReview(raw.String())
}

func parseApprovalReview(raw string) (approvalReview, bool) {
	fields := approvalAdviceObject([]byte(raw))
	decision, hasDecision := fields["decision"].(string)
	reason, hasReason := fields["reason"].(string)
	if len(fields) != 2 || !hasDecision || !hasReason {
		return approvalReview{}, false
	}
	result := approvalReview{decision, strings.TrimSpace(reason)}
	return result, (result.Decision == "approve" || result.Decision == "deny") &&
		result.Reason != "" && utf8.RuneCountInString(result.Reason) <= 220 &&
		!strings.ContainsFunc(result.Reason, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) })
}
