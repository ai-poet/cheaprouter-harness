package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const (
	smartApprovalTimeout     = 15 * time.Second
	smartApprovalMaxTokens   = int64(256)
	smartApprovalMaxBytes    = 1024
	smartApprovalMaxArgBytes = 32768
	smartApprovalSystem      = `You are a conservative security pre-reviewer operating under Smart Permission. Evaluate one bounded, non-high-risk tool approval request.
Return STRICT JSON only: {"decision":"approve"|"deny"|"ask","reason":"one short sentence"}
Rules:
- "approve": safe, routine, reversible, local development operations clearly aligned with the user's request (running unit tests, builds, linters, type checks, read-only git/workspace inspection, creating or editing versioned studio documents, spreadsheets, or media assets inside the current project).
- "deny": clearly unsafe, out-of-scope, or harmful operations.
- "ask": whenever safety, scope, or user intent cannot be established with high confidence — escalate to manual human review.`
)

func decodeStrictJSONObject(raw []byte, maxBytes int) (map[string]any, bool) {
	if len(raw) == 0 || len(raw) > maxBytes || !utf8.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]any)
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, dup := fields[key]; dup {
			return nil, false
		}
		var val any
		if err := d.Decode(&val); err != nil {
			return nil, false
		}
		fields[key] = val
	}
	if _, err := d.Token(); err != nil {
		return nil, false
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, false
	}
	return fields, true
}

func parseSmartApprovalDecision(raw string) (decision, reason string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	fields, valid := decodeStrictJSONObject([]byte(trimmed), smartApprovalMaxBytes)
	if !valid || len(fields) != 2 {
		return "", "", false
	}
	decRaw, hasDecision := fields["decision"].(string)
	reasonRaw, hasReason := fields["reason"].(string)
	if !hasDecision || !hasReason {
		return "", "", false
	}
	cleanReason := strings.TrimSpace(reasonRaw)
	if utf8.RuneCountInString(cleanReason) > 220 ||
		strings.ContainsFunc(cleanReason, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) {
		return "", "", false
	}
	switch strings.ToLower(strings.TrimSpace(decRaw)) {
	case "approve":
		if cleanReason == "" {
			return "", "", false
		}
		return "approve", cleanReason, true
	case "deny":
		if cleanReason == "" {
			return "", "", false
		}
		return "deny", cleanReason, true
	case "ask", "abstain":
		return "ask", cleanReason, true
	default:
		return "", "", false
	}
}

// smartApprovalHighRiskReason deterministically classifies operations that
// MUST fall back to manual human approval regardless of model output.
func smartApprovalHighRiskReason(approval protocol.ConversationApproval, call canonical.ToolRequest, tool *Tool) (string, bool) {
	_ = approval
	if tool == nil || tool.Binding == nil || tool.Binding.Owner != (protocol.PluginReference{}) || tool.Binding.Module != "" || tool.Binding.Operation == nil {
		return "external, plugin, or MCP tool requires manual approval", true
	}
	if *tool.Binding.Operation != protocol.ToolOperationRunCommand {
		return "non-command mutating operation requires manual approval", true
	}
	trimmed := strings.TrimSpace(string(call.Arguments))
	if len(trimmed) == 0 || len(trimmed) > smartApprovalMaxArgBytes {
		return "command arguments exceed automatic inspection limit", true
	}
	// Reject duplicate keys or trailing tokens so parser differentials cannot
	// hide a high-risk command behind a benign duplicate key.
	if _, valid := decodeStrictJSONObject([]byte(trimmed), smartApprovalMaxArgBytes); !valid {
		return "unparseable or ambiguous command arguments require manual approval", true
	}
	var args struct {
		Command    string  `json:"command"`
		Cwd        *string `json:"cwd"`
		WorkingDir *string `json:"working_directory"`
		Background bool    `json:"background"`
		Service    bool    `json:"service"`
		PTY        bool    `json:"pty"`
		FollowUp   bool    `json:"follow_up"`
	}
	if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
		return "unparseable command arguments require manual approval", true
	}
	if args.Background || args.Service || args.PTY || args.FollowUp {
		return "background, service, or interactive command requires manual approval", true
	}
	for _, dir := range []*string{args.Cwd, args.WorkingDir} {
		if dir != nil {
			d := strings.TrimSpace(*dir)
			if strings.HasPrefix(d, "/") || strings.HasPrefix(d, "~") || strings.Contains(d, "..") || strings.Contains(d, ":") {
				return "command targeting external working directory requires manual approval", true
			}
		}
	}
	return commandHighRiskReason(args.Command)
}

var highRiskSensitiveMarkers = []string{
	".ssh", "id_rsa", "id_ed25519", ".aws", ".kube", ".gnupg", ".netrc",
	".env", "/etc/shadow", "/etc/passwd", "keychain", ".sailry",
	"credentials", "api_key", "apikey", "secret", "passwd",
}

var highRiskCommands = map[string]string{
	"rmdir":       "filesystem deletion requires manual approval",
	"mkfs":        "disk formatting requires manual approval",
	"dd":          "raw disk operation requires manual approval",
	"fdisk":       "disk partitioning requires manual approval",
	"parted":      "disk partitioning requires manual approval",
	"shred":       "destructive file wipe requires manual approval",
	"wipefs":      "filesystem wipe requires manual approval",
	"truncate":    "file truncation requires manual approval",
	"format":      "disk formatting requires manual approval",
	"del":         "file deletion requires manual approval",
	"erase":       "file deletion requires manual approval",
	"rd":          "directory removal requires manual approval",
	"remove-item": "file removal requires manual approval",
	"sudo":        "privilege escalation requires manual approval",
	"su":          "privilege escalation requires manual approval",
	"doas":        "privilege escalation requires manual approval",
	"runas":       "privilege escalation requires manual approval",
	"chmod":       "permission change requires manual approval",
	"chown":       "ownership change requires manual approval",
	"chgrp":       "group ownership change requires manual approval",
	"passwd":      "account modification requires manual approval",
	"useradd":     "user modification requires manual approval",
	"userdel":     "user modification requires manual approval",
	"usermod":     "user modification requires manual approval",
	"groupadd":    "group modification requires manual approval",
	"systemctl":   "service control requires manual approval",
	"launchctl":   "service control requires manual approval",
	"service":     "service control requires manual approval",
	"shutdown":    "system power control requires manual approval",
	"reboot":      "system power control requires manual approval",
	"halt":        "system power control requires manual approval",
	"poweroff":    "system power control requires manual approval",
	"kill":        "process termination requires manual approval",
	"killall":     "process termination requires manual approval",
	"pkill":       "process termination requires manual approval",
	"reg":         "registry modification requires manual approval",
	"regedit":     "registry modification requires manual approval",
	"bcdedit":     "boot configuration modification requires manual approval",
	"sc":          "Windows service control requires manual approval",
	"iptables":    "firewall modification requires manual approval",
	"ufw":         "firewall modification requires manual approval",
	"nft":         "firewall modification requires manual approval",
	"mount":       "filesystem mount requires manual approval",
	"umount":      "filesystem unmount requires manual approval",
	"crontab":     "scheduled task modification requires manual approval",
	"eval":        "dynamic shell evaluation requires manual approval",
	"exec":        "process replacement requires manual approval",
	"source":      "shell script sourcing requires manual approval",
	".":           "shell script sourcing requires manual approval",
	"sh":          "subshell execution requires manual approval",
	"bash":        "subshell execution requires manual approval",
	"zsh":         "subshell execution requires manual approval",
	"dash":        "subshell execution requires manual approval",
	"fish":        "subshell execution requires manual approval",
	"cmd":         "subshell execution requires manual approval",
	"powershell":  "subshell execution requires manual approval",
	"pwsh":        "subshell execution requires manual approval",
	"xargs":       "indirect command execution requires manual approval",
	"env":         "indirect command execution requires manual approval",
	"nohup":       "detached command execution requires manual approval",
	"setsid":      "detached command execution requires manual approval",
	"screen":      "detached session command requires manual approval",
	"tmux":        "detached session command requires manual approval",
	"at":          "scheduled command execution requires manual approval",
	"batch":       "scheduled command execution requires manual approval",
	"curl":        "network transfer requires manual approval",
	"wget":        "network transfer requires manual approval",
	"ssh":         "remote shell requires manual approval",
	"scp":         "remote file transfer requires manual approval",
	"sftp":        "remote file transfer requires manual approval",
	"rsync":       "remote file sync requires manual approval",
	"nc":          "raw network socket requires manual approval",
	"ncat":        "raw network socket requires manual approval",
	"socat":       "raw network socket requires manual approval",
	"telnet":      "remote network session requires manual approval",
	"ftp":         "remote file transfer requires manual approval",
	"kubectl":     "cluster control command requires manual approval",
	"helm":        "cluster deployment command requires manual approval",
	"terraform":   "infrastructure command requires manual approval",
	"tofu":        "infrastructure command requires manual approval",
	"pulumi":      "infrastructure command requires manual approval",
	"aws":         "cloud CLI command requires manual approval",
	"gcloud":      "cloud CLI command requires manual approval",
	"az":          "cloud CLI command requires manual approval",
	"vercel":      "deployment command requires manual approval",
	"netlify":     "deployment command requires manual approval",
	"fly":         "deployment command requires manual approval",
	"flyctl":      "deployment command requires manual approval",
}

func commandHighRiskReason(command string) (string, bool) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return "empty command requires manual approval", true
	}
	lower := strings.ToLower(trimmed)
	for _, seq := range []string{"$(", "`", "<(", ">(", "> /", ">> /", ">/", ">>/", "> ~", ">> ~", "> ..", ">..", ">> .."} {
		if strings.Contains(lower, seq) {
			return "shell substitution or external redirection requires manual approval", true
		}
	}
	for _, marker := range highRiskSensitiveMarkers {
		if strings.Contains(lower, marker) {
			return "command references sensitive credentials or system paths", true
		}
	}
	for _, segment := range splitCommandSegments(trimmed) {
		tokens := strings.Fields(segment)
		// Skip leading VAR=VALUE environment assignments.
		for len(tokens) > 0 && strings.Contains(tokens[0], "=") && !strings.HasPrefix(tokens[0], "-") {
			tokens = tokens[1:]
		}
		if len(tokens) == 0 {
			continue
		}
		rawExe := strings.Trim(tokens[0], `"'`)
		rawExe = strings.TrimLeft(rawExe, `\`)
		exe := strings.ToLower(path.Base(strings.ReplaceAll(rawExe, "\\", "/")))
		exe = strings.TrimSuffix(exe, ".exe")
		if reason, blocked := highRiskCommands[exe]; blocked {
			return reason, true
		}
		if strings.HasPrefix(exe, "mkfs.") {
			return "disk formatting requires manual approval", true
		}
		rest := tokens[1:]
		switch exe {
		case "rm":
			for _, tok := range rest {
				lt := strings.ToLower(tok)
				if lt == "--recursive" || lt == "--force" || lt == "/" || lt == "~" || strings.HasPrefix(lt, "/") || strings.Contains(lt, "..") || strings.Contains(lt, "*") {
					return "destructive file removal requires manual approval", true
				}
				if strings.HasPrefix(lt, "-") && !strings.HasPrefix(lt, "--") && strings.ContainsAny(lt[1:], "rf") {
					return "recursive or forced file removal requires manual approval", true
				}
			}
			return "file removal requires manual approval", true
		case "git":
			i := 0
			for i < len(rest) && strings.HasPrefix(rest[i], "-") {
				flag := rest[i]
				lf := strings.ToLower(flag)
				switch {
				case flag == "-c" || strings.HasPrefix(lf, "--config-env") || strings.HasPrefix(lf, "--exec-path") || strings.HasPrefix(lf, "--git-dir") || strings.HasPrefix(lf, "--work-tree"):
					return "git override flag requires manual approval", true
				case flag == "-C":
					if i+1 >= len(rest) {
						return "git -C requires manual approval", true
					}
					dir := strings.Trim(rest[i+1], `"'`)
					if strings.HasPrefix(dir, "/") || strings.HasPrefix(dir, "~") || strings.Contains(dir, "..") {
						return "git targeting external directory requires manual approval", true
					}
					i += 2
				default:
					i++
				}
			}
			if i >= len(rest) {
				continue
			}
			sub := strings.ToLower(strings.Trim(rest[i], `"'`))
			subArgs := rest[i+1:]
			switch sub {
			case "push", "clean", "rebase", "filter-branch", "filter-repo":
				return "mutating or remote git command requires manual approval", true
			case "reset":
				for _, tok := range subArgs {
					if strings.EqualFold(tok, "--hard") {
						return "git reset --hard requires manual approval", true
					}
				}
			case "branch":
				for _, tok := range subArgs {
					if tok == "-D" || strings.EqualFold(tok, "--delete") {
						return "git branch deletion requires manual approval", true
					}
				}
			case "tag":
				for _, tok := range subArgs {
					if tok == "-d" || strings.EqualFold(tok, "--delete") {
						return "git tag deletion requires manual approval", true
					}
				}
			case "remote":
				if len(subArgs) > 0 {
					action := strings.ToLower(subArgs[0])
					if action == "add" || action == "remove" || action == "rm" || action == "set-url" {
						return "git remote mutation requires manual approval", true
					}
				}
			case "config":
				for _, tok := range subArgs {
					lt := strings.ToLower(tok)
					if lt == "--global" || lt == "--system" {
						return "global git config mutation requires manual approval", true
					}
				}
			}
		case "npm", "pnpm", "yarn", "cargo":
			if len(rest) > 0 && strings.EqualFold(rest[0], "publish") {
				return "package publishing requires manual approval", true
			}
		case "twine":
			if len(rest) > 0 && strings.EqualFold(rest[0], "upload") {
				return "package publishing requires manual approval", true
			}
		case "docker", "podman":
			if len(rest) > 0 {
				sub := strings.ToLower(rest[0])
				if sub == "push" || sub == "rm" || sub == "rmi" || sub == "system" || sub == "run" || sub == "exec" {
					return "container mutation requires manual approval", true
				}
			}
		case "gh":
			if len(rest) > 0 {
				sub := strings.ToLower(rest[0])
				if sub == "release" || sub == "auth" || sub == "repo" || (sub == "pr" && len(rest) > 1 && (strings.EqualFold(rest[1], "merge") || strings.EqualFold(rest[1], "close"))) {
					return "GitHub remote mutation requires manual approval", true
				}
			}
		case "python", "python3", "node", "perl", "ruby", "php":
			for _, tok := range rest {
				if tok == "-c" || tok == "-e" || tok == "-r" {
					return "inline script execution requires manual approval", true
				}
			}
		case "find":
			for _, tok := range rest {
				lt := strings.ToLower(tok)
				if lt == "-exec" || lt == "-execdir" || lt == "-delete" {
					return "find with execution or deletion requires manual approval", true
				}
			}
		}
	}
	return "", false
}

func splitCommandSegments(command string) []string {
	replacer := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n")
	parts := strings.Split(replacer.Replace(command), "\n")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func smartApprovalPrompt(inv *store.AgentInvocation, toolName string, arguments json.RawMessage) string {
	var b strings.Builder
	scope := "projectless conversation"
	if inv.Session.Project != nil {
		scope = "project conversation (reversible project file edits are already allowed)"
	}
	fmt.Fprintf(&b, "Scope: %s\nTool: %s\n", scope, toolName)
	if msg := strings.TrimSpace(inv.Message.Text); msg != "" {
		msg = truncateUTF8Bytes(msg, 600)
		fmt.Fprintf(&b, "User request: %s\n", msg)
	}
	if args := strings.TrimSpace(string(arguments)); args != "" {
		args = truncateUTF8Bytes(args, smartApprovalMaxArgBytes)
		fmt.Fprintf(&b, "Arguments: %s\n", args)
	}
	b.WriteString("Reply with JSON only.")
	return b.String()
}

// reviewSmartApproval attempts automated pre-review for a pending approval when
// SmartApproval is enabled. High-risk operations, inconclusive answers, "ask"
// decisions, and transport errors always return false so the caller surfaces a
// manual human approval fallback.
func (r *Runtime) reviewSmartApproval(x *execution, approval protocol.ConversationApproval, call canonical.ToolRequest, tool *Tool) bool {
	if !r.smartApproval {
		return false
	}
	// Deterministic high-risk gate runs BEFORE any model invocation and can
	// never be overridden by model output.
	if _, highRisk := smartApprovalHighRiskReason(approval, call, tool); highRisk {
		return false
	}
	inv := x.inv
	if inv == nil || inv.Provider == nil || r.model == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(x.ctx, smartApprovalTimeout)
	defer cancel()

	binding, err := model.Capture(*inv.Provider, inv.Turn.Config, inv.Secret, approval.Session)
	if err != nil {
		return false
	}
	binding, output := model.ForSuggestions(binding, smartApprovalMaxTokens)
	languageModel, err := r.model(ctx, binding)
	if err != nil {
		return x.ctx.Err() != nil
	}
	if model.RouteOf(languageModel, binding.Session).Session {
		binding.Session = protocol.SessionID{}
		if languageModel, err = r.model(ctx, binding); err != nil {
			return x.ctx.Err() != nil
		}
		if model.RouteOf(languageModel, binding.Session).Session {
			return false
		}
	}
	req := canonical.NewRecord(approval.Turn, "message", canonical.NewMessage(canonical.User, canonical.Text(0, smartApprovalPrompt(inv, call.Name, call.Arguments))), r.clock.Now())
	modelCall, err := model.BuildCall(binding, model.Request{System: smartApprovalSystem, Records: []canonical.Record{req}, MaxOutputTokens: &output})
	if err != nil {
		return false
	}
	var text strings.Builder
	var invalidStream bool
	collect := func(part fantasy.StreamPart) bool {
		switch part.Type {
		case fantasy.StreamPartTypeToolInputStart, fantasy.StreamPartTypeToolInputDelta, fantasy.StreamPartTypeToolInputEnd, fantasy.StreamPartTypeToolCall:
			invalidStream = true
			return false
		case fantasy.StreamPartTypeTextDelta:
			if len(part.Delta) > smartApprovalMaxBytes-text.Len() {
				invalidStream = true
				return false
			}
			text.WriteString(part.Delta)
		}
		return true
	}
	if err = model.Run(model.WithCooldown(ctx, r.cooldowns, model.CredentialCooldownKey(binding)), languageModel, modelCall, model.SummaryPurpose, r.clock, nil, collect, nil); err != nil {
		return x.ctx.Err() != nil
	}
	if invalidStream {
		return false
	}
	decisionKind, reason, ok := parseSmartApprovalDecision(text.String())
	if !ok || decisionKind == "ask" {
		// Inconclusive output or explicit escalation always falls back to manual review.
		return false
	}
	return r.resolveSmartApproval(x, inv, approval, decisionKind, reason)
}

func (r *Runtime) resolveSmartApproval(x *execution, inv *store.AgentInvocation, approval protocol.ConversationApproval, decisionKind, reason string) bool {
	r.decisions.Lock()
	defer r.decisions.Unlock()
	publication := r.LockPublication()
	defer publication()

	var resolved protocol.ConversationApproval
	var changed bool
	var alreadySettled bool
	err := r.db.Write(x.ctx, func(db *sql.Conn) error {
		cur, err := store.ReadApproval(x.ctx, db, approval.ID)
		if err != nil {
			return err
		}
		if cur.State != protocol.ConversationApprovalStatePending {
			alreadySettled = true
			return nil
		}
		dec := protocol.ConversationDecision{Kind: decisionKind}
		if decisionKind == "deny" && reason != "" {
			r := reason
			dec = protocol.ConversationDecision{Kind: "deny_with_reason", Data: &r}
		}
		var events []protocol.Event
		resolved, events, err = store.ResolveApproval(x.ctx, db, protocol.CommandResolveApprovalPayload{
			Session:  approval.Session,
			Approval: approval.ID,
			Decision: dec,
		})
		if err != nil {
			return err
		}
		changed = true
		_, err = store.RecordEvents(x.ctx, db, r.node, events)
		return err
	})
	if err != nil {
		return x.ctx.Err() != nil
	}
	if alreadySettled {
		return true
	}
	if !changed {
		return false
	}
	r.publish()
	r.feed.Publish(resolved.Session, protocol.ConversationChange{Kind: "approval", Data: resolved})
	if inv.Session.Delegation != nil && *inv.Session.Delegation != nil {
		r.RefreshCommitted((*inv.Session.Delegation).Session, inv.Run.Turn)
	}
	select {
	case x.wake <- struct{}{}:
	default:
	}
	return true
}

func (r *Runtime) notifyManualApprovalFallback(x *execution, approval protocol.ConversationApproval) {
	publication := r.LockPublication()
	defer publication()
	var emitted bool
	err := r.db.Write(x.ctx, func(db *sql.Conn) error {
		events, err := store.NotifyWaitingApproval(x.ctx, db, approval.Session, approval.Turn, r.clock.Now())
		if err != nil || len(events) == 0 {
			return err
		}
		emitted = true
		_, err = store.RecordEvents(x.ctx, db, r.node, events)
		return err
	})
	if err != nil || !emitted {
		return
	}
	r.publish()
	r.RefreshCommitted(approval.Session)
}
