package node

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestBotSkillSanitizeTextPassesValidation(t *testing.T) {
	longChineseDesc := strings.Repeat("面向中国执业律师与中小企业法务的一体化办案工作台。\n\t", 20)
	name := sanitizeRoleSkillText("技能封装大师\n\tExtra", 120, "skill")
	desc := sanitizeRoleSkillText(longChineseDesc, 480, name)
	if !utf8.ValidString(desc) || len(desc) > 512 {
		t.Fatalf("sanitized description invalid UTF-8 or too long: bytes=%d", len(desc))
	}
	if strings.ContainsAny(desc, "\n\r\t") {
		t.Fatalf("sanitized description still contains control chars: %q", desc)
	}
	if _, err := store.ValidateRoleSkill(protocol.RoleSkill{
		ID:          sanitizeRoleSkillID("skill-packager"),
		Name:        name,
		Description: desc,
		Content:     "# Skill\nGuidance body.",
	}); err != nil {
		t.Fatalf("expected sanitized skill to pass ValidateRoleSkill, got: %v", err)
	}
	if fallback := sanitizeRoleSkillID("中文技能"); !strings.HasPrefix(fallback, "bot-skill-") {
		t.Fatalf("non-ASCII id fallback = %q, want bot-skill- prefix", fallback)
	}
}

func TestBotSkillInstallFromBuiltinAndLifecycle(t *testing.T) {
	node := nodeFixture(t)
	roleDraft := protocol.DefaultRoleProfile()
	roleDraft.ID, roleDraft.Key, roleDraft.Name, roleDraft.Instructions = protocol.NewRoleID(), "skill-bot", "Skill Bot", "Help carefully."
	created := commandFixture(t, node, protocol.Command{
		Kind: "put_role",
		Data: protocol.CommandPutRolePayload{Role: roleDraft},
	})
	role, ok := dispatchPayload[protocol.RoleProfile](created.Data)
	if !ok {
		t.Fatalf("put_role output = %+v", created)
	}

	// Missing global skill returns not_found and does not mutate the role.
	rev := role.Revision
	missing := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "install_role_skill",
		Data: protocol.InstallRoleSkill{
			Role:             role.ID,
			GlobalSkillID:    "nonexistent:skill",
			ExpectedRevision: &rev,
		},
	}))
	if missing.Fault == nil || missing.Fault.Code != protocol.ErrorCodeNotFound {
		t.Fatalf("missing global skill = %+v, want not_found", missing)
	}

	// Install the application-embedded built-in skill onto the Bot.
	installedReply := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "install_role_skill",
		Data: protocol.InstallRoleSkill{
			Role:             role.ID,
			GlobalSkillID:    "builtin:image-generation",
			SourceID:         "official",
			ExpectedRevision: &rev,
		},
	}))
	if installedReply.Fault != nil || installedReply.Output.Kind != "role" {
		t.Fatalf("install_role_skill failed: %+v", installedReply)
	}
	role, _ = dispatchPayload[protocol.RoleProfile](installedReply.Output.Data)
	if role.Revision != rev+1 || len(role.BotSkills) != 1 || role.BotSkills[0].ID != "image-generation" ||
		role.BotSkills[0].Origin != protocol.RoleSkillOriginInstalled || !role.BotSkills[0].IsEnabled() {
		t.Fatalf("installed role skills = %+v", role.BotSkills)
	}

	// Read back full payload and verify provenance.
	listed := commandFixture(t, node, protocol.Command{Kind: "read_role_skills", Data: protocol.ReadRoleSkills{Role: role.ID}})
	skills, ok := listed.Data.([]protocol.RoleSkill)
	if !ok || len(skills) != 1 || skills[0].ID != "image-generation" || skills[0].Source == nil ||
		skills[0].Source.Kind != "bundled" || skills[0].Source.Package != "builtin" || skills[0].Source.SourceID != "official" {
		t.Fatalf("read_role_skills = %+v", listed)
	}

	// Toggle disabled, checking stale revision rejection first.
	disable := false
	staleRev := rev
	stale := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "set_role_skill_enabled",
		Data: protocol.SetRoleSkillEnabled{
			Role: role.ID, SkillID: "image-generation", Enabled: &disable, ExpectedRevision: &staleRev,
		},
	}))
	if stale.Fault == nil || stale.Fault.Code != protocol.ErrorCodeRevisionConflict {
		t.Fatalf("stale set_role_skill_enabled = %+v, want revision_conflict", stale)
	}
	curRev := role.Revision
	toggled := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "set_role_skill_enabled",
		Data: protocol.SetRoleSkillEnabled{
			Role: role.ID, SkillID: "image-generation", Enabled: &disable, ExpectedRevision: &curRev,
		},
	}))
	if toggled.Fault != nil {
		t.Fatalf("set_role_skill_enabled failed: %+v", toggled)
	}
	role, _ = dispatchPayload[protocol.RoleProfile](toggled.Output.Data)
	if len(role.BotSkills) != 1 || role.BotSkills[0].IsEnabled() {
		t.Fatalf("expected disabled bot skill summary, got %+v", role.BotSkills)
	}

	// Remove the skill cleanly.
	curRev = role.Revision
	removed := dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{
		Kind: "remove_role_skill",
		Data: protocol.RemoveRoleSkill{Role: role.ID, SkillID: "image-generation", ExpectedRevision: &curRev},
	}))
	if removed.Fault != nil {
		t.Fatalf("remove_role_skill failed: %+v", removed)
	}
	role, _ = dispatchPayload[protocol.RoleProfile](removed.Output.Data)
	if len(role.BotSkills) != 0 {
		t.Fatalf("expected empty bot skills after removal, got %+v", role.BotSkills)
	}
}
