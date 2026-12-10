package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const loadBotSkillTool = "load_bot_skill"

// Static schema without a dynamic enum keeps Prompt Cache Breakpoint #1
// (tools[]) byte-identical across speaker switches and skill edits.
const loadBotSkillSchema = `{"type":"object","additionalProperties":false,"required":["skill"],"properties":{"skill":{"type":"string","description":"The skill id listed in <bot-skills>."}}}`

func isBotSkillToolName(name string) bool {
	return name == loadBotSkillTool
}

func filterEnabledBotSkills(skills []protocol.RoleSkillSummary) []protocol.RoleSkillSummary {
	if len(skills) == 0 {
		return nil
	}
	out := make([]protocol.RoleSkillSummary, 0, len(skills))
	for _, sk := range skills {
		if sk.IsEnabled() {
			out = append(out, sk)
		}
	}
	return out
}

func (r *Runtime) resolveBotSkillSummaries(ctx context.Context, role *protocol.RoleProfile) []protocol.RoleSkillSummary {
	if role == nil {
		return nil
	}
	if len(role.BotSkills) > 0 {
		out := filterEnabledBotSkills(role.BotSkills)
		slices.SortFunc(out, func(a, b protocol.RoleSkillSummary) int { return strings.Compare(a.ID, b.ID) })
		return out
	}
	if r.db == nil || role.ID == (protocol.RoleID{}) {
		return nil
	}
	var loaded []protocol.RoleSkillSummary
	_ = r.db.Read(ctx, func(db *sql.Conn) error {
		summaries, err := store.ReadRoleSkillSummaries(ctx, db, []protocol.RoleID{role.ID})
		if err != nil {
			return err
		}
		loaded = filterEnabledBotSkills(summaries[role.ID])
		return nil
	})
	return loaded
}

// discussionHasBotSkills reports whether the active speaker or any member in
// the discussion roster has enabled Bot-private skills. Keeping the fixed tool
// enabled whenever any roster member owns enabled private skills preserves a
// stable tools[] surface across speaker switches.
func (r *Runtime) discussionHasBotSkills(x *execution) bool {
	if len(x.botSkills) > 0 {
		return true
	}
	var ids []protocol.RoleID
	seen := map[protocol.RoleID]bool{}
	add := func(id protocol.RoleID) {
		if id != (protocol.RoleID{}) && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, profile := range x.inv.Turn.Roles.Profiles {
		if len(filterEnabledBotSkills(profile.BotSkills)) > 0 {
			return true
		}
		add(profile.ID)
	}
	if len(ids) == 0 || r.db == nil {
		return false
	}
	found := false
	_ = r.db.Read(x.ctx, func(db *sql.Conn) error {
		summaries, err := store.ReadRoleSkillSummaries(x.ctx, db, ids)
		if err != nil {
			return err
		}
		for _, list := range summaries {
			if len(filterEnabledBotSkills(list)) > 0 {
				found = true
				break
			}
		}
		return nil
	})
	return found
}

func formatBotSkillCatalog(skills []protocol.RoleSkillSummary) string {
	if len(skills) == 0 {
		return ""
	}
	sorted := slices.Clone(skills)
	slices.SortFunc(sorted, func(a, b protocol.RoleSkillSummary) int { return strings.Compare(a.ID, b.ID) })
	var b strings.Builder
	b.WriteString("<bot-skills>\n")
	b.WriteString("Private skills belonging exclusively to this Bot (isolated from global skills). Call load_bot_skill(skill) when a task matches a skill's methodology. Private skills are read-only guidance and grant no command or filesystem permission.\n")
	for _, s := range sorted {
		fmt.Fprintf(&b, "- %s (%s): %s\n", s.ID, s.Name, s.Description)
	}
	b.WriteString("</bot-skills>")
	return b.String()
}

func appendRolePolicyBlock(base, addition string) string {
	base = strings.TrimSpace(base)
	addition = strings.TrimSpace(addition)
	if base == "" {
		return addition
	}
	if addition == "" {
		return base
	}
	return base + "\n\n" + addition
}

func (r *Runtime) botSkillTools(x *execution) []Tool {
	if x.sessionRoute || x.botMemoryScoped {
		return nil
	}
	loadTool := jsonTool(
		loadBotSkillTool,
		"Load the complete SKILL.md guidance for one of this Bot's own private skills listed in <bot-skills>. Isolated to the active Bot; grants no command or filesystem permission.",
		loadBotSkillSchema,
		true,
		false,
		func(ctx context.Context, call canonical.ToolRequest) ToolResult {
			if ctx.Err() != nil || x.ctx.Err() != nil {
				return invalidTool("bot skill invocation is no longer active")
			}
			var args struct {
				Skill string `json:"skill"`
			}
			if json.Unmarshal(call.Arguments, &args) != nil || strings.TrimSpace(args.Skill) == "" {
				return invalidTool("invalid bot skill arguments")
			}
			role := x.actingBot()
			if role == nil || role.ID == (protocol.RoleID{}) {
				return invalidTool("no active bot role owns private skills")
			}
			if r.db == nil {
				return ToolResult{Failure: &protocol.Fault{Code: protocol.ErrorCodeNotConfigured, Message: "bot skill store is unavailable"}}
			}
			var skill *protocol.RoleSkill
			err := r.db.Read(ctx, func(db *sql.Conn) error {
				var readErr error
				skill, readErr = store.ReadRoleSkill(ctx, db, role.ID, args.Skill)
				return readErr
			})
			if err != nil {
				return toolFault(err)
			}
			if skill == nil || !skill.IsEnabled() {
				return invalidTool("bot private skill not found for active bot: " + args.Skill)
			}
			return ToolResult{Value: map[string]any{
				"skill":       skill.ID,
				"name":        skill.Name,
				"description": skill.Description,
				"content":     skill.Content,
			}}
		},
	)
	return []Tool{loadTool}
}
