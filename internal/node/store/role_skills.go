package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const (
	maxRoleSkillsPerBot      = 32
	maxRoleSkillIDBytes      = 64
	maxRoleSkillNameBytes    = 128
	maxRoleSkillDescBytes    = 512
	maxRoleSkillContentBytes = 64 * 1024
)

// Private data belongs to one canonical role, not to a cache or followed
// copy. Require a verified actor even on a local Node: CurrentUser's fallback
// and the configuration-apply context are not private-data authority.
func privateBotRole(ctx context.Context, db *sql.Conn, role protocol.RoleID) (*protocol.RoleProfile, error) {
	if role == (protocol.RoleID{}) {
		return nil, invalid("role id is required")
	}
	if _, ok := UserFromContext(ctx); !ok {
		return nil, fault(protocol.ErrorCodePermissionDenied, "bot private data requires an authenticated user")
	}
	user, cached, err := configurationCacheUser(ctx, db)
	if err != nil {
		return nil, err
	}
	if cached {
		return nil, fault(protocol.ErrorCodePermissionDenied, "configuration is managed by its controller")
	}
	current, err := readBody[protocol.RoleProfile](ctx, db,
		"SELECT body FROM roles WHERE id=?1 AND user=?2", role.String(), user.ID.String())
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, fault(protocol.ErrorCodeNotFound, "role does not exist")
	}
	origin, err := configurationOrigin(ctx, db, "roles", role.String())
	if err != nil {
		return nil, err
	}
	if origin != nil {
		return nil, fault(protocol.ErrorCodePermissionDenied, "configuration is read-only on a following host")
	}
	return current, nil
}

func validRoleSkillID(id string) bool {
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	if len(id) == 0 || len(id) > maxRoleSkillIDBytes || !alnum(id[0]) || !alnum(id[len(id)-1]) {
		return false
	}
	for i := range len(id) {
		if c := id[i]; !alnum(c) && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validatedRoleSkill(skill protocol.RoleSkill) (protocol.RoleSkill, error) {
	skill.ID = strings.TrimSpace(skill.ID)
	skill.Name = strings.TrimSpace(skill.Name)
	skill.Description = strings.TrimSpace(skill.Description)
	if !validRoleSkillID(skill.ID) {
		return protocol.RoleSkill{}, invalid("bot skill id is invalid")
	}
	validLabel := func(label string, limit int) bool {
		return label != "" && len(label) <= limit && utf8.ValidString(label) && !strings.ContainsFunc(label, unicode.IsControl)
	}
	if !validLabel(skill.Name, maxRoleSkillNameBytes) {
		return protocol.RoleSkill{}, invalid("bot skill name is invalid")
	}
	if !validLabel(skill.Description, maxRoleSkillDescBytes) {
		return protocol.RoleSkill{}, invalid("bot skill description is invalid")
	}
	if len(skill.Content) > maxRoleSkillContentBytes || !utf8.ValidString(skill.Content) || strings.TrimSpace(skill.Content) == "" {
		return protocol.RoleSkill{}, invalid("bot skill content is invalid or exceeds the limit")
	}
	hash := sha256.New()
	for _, field := range []struct{ key, value string }{
		{"id", skill.ID}, {"name", skill.Name}, {"description", skill.Description}, {"content", skill.Content},
	} {
		fmt.Fprintf(hash, "%s:%d:%s\n", field.key, len(field.value), field.value)
	}
	skill.Digest = fmt.Sprintf("sha256:%x", hash.Sum(nil))
	return skill, nil
}

// ReadRoleSkills lists the owner's private skill payloads in skill ID order.
func ReadRoleSkills(ctx context.Context, db *sql.Conn, role protocol.RoleID) ([]protocol.RoleSkill, error) {
	if _, err := privateBotRole(ctx, db, role); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT skill_id,name,description,content,digest FROM role_skills WHERE role=?1 ORDER BY skill_id", role.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	skills := []protocol.RoleSkill{}
	for rows.Next() {
		var skill protocol.RoleSkill
		if err := rows.Scan(&skill.ID, &skill.Name, &skill.Description, &skill.Content, &skill.Digest); err != nil {
			return nil, err
		}
		skills = append(skills, skill)
	}
	return skills, rows.Err()
}

// PutRoleSkill upserts a private skill and advances the role's revision in the
// same Handle.Write callback. The returned role does not contain skill bodies.
func PutRoleSkill(ctx context.Context, db *sql.Conn, role protocol.RoleID, expected uint64, skill protocol.RoleSkill) (protocol.RoleProfile, error) {
	current, err := privateBotRole(ctx, db, role)
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	if err := checkRevision(current.Revision, expected); err != nil {
		return protocol.RoleProfile{}, err
	}
	skill, err = validatedRoleSkill(skill)
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM role_skills WHERE role=?1 AND skill_id<>?2", role.String(), skill.ID).Scan(&count); err != nil {
		return protocol.RoleProfile{}, err
	}
	if count >= maxRoleSkillsPerBot {
		return protocol.RoleProfile{}, invalid("bot exceeds maximum private skills limit")
	}
	if err := writeRoleSkill(ctx, db, role, skill); err != nil {
		return protocol.RoleProfile{}, err
	}
	return writeRoleSkillRevision(ctx, db, role, *current)
}

func writeRoleSkill(ctx context.Context, db *sql.Conn, role protocol.RoleID, skill protocol.RoleSkill) error {
	_, err := db.ExecContext(ctx, `INSERT INTO role_skills(role,skill_id,name,description,content,digest) VALUES(?1,?2,?3,?4,?5,?6)
ON CONFLICT(role,skill_id) DO UPDATE SET name=excluded.name,description=excluded.description,content=excluded.content,digest=excluded.digest`,
		role.String(), skill.ID, skill.Name, skill.Description, skill.Content, skill.Digest)
	return err
}

// RemoveRoleSkill removes an existing private skill and advances the role's
// revision in the same Handle.Write callback.
func RemoveRoleSkill(ctx context.Context, db *sql.Conn, role protocol.RoleID, expected uint64, skillID string) (protocol.RoleProfile, error) {
	current, err := privateBotRole(ctx, db, role)
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	if err := checkRevision(current.Revision, expected); err != nil {
		return protocol.RoleProfile{}, err
	}
	skillID = strings.TrimSpace(skillID)
	if !validRoleSkillID(skillID) {
		return protocol.RoleProfile{}, invalid("bot skill id is invalid")
	}
	result, err := db.ExecContext(ctx, "DELETE FROM role_skills WHERE role=?1 AND skill_id=?2", role.String(), skillID)
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	if count == 0 {
		return protocol.RoleProfile{}, fault(protocol.ErrorCodeNotFound, "bot skill does not exist")
	}
	return writeRoleSkillRevision(ctx, db, role, *current)
}

func writeRoleSkillRevision(ctx context.Context, db *sql.Conn, id protocol.RoleID, role protocol.RoleProfile) (protocol.RoleProfile, error) {
	revision, err := nextRevision(role.Revision)
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	role.Revision = revision
	return writeRoleSkillSummaries(ctx, db, id, role)
}

func writeRoleSkillSummaries(ctx context.Context, db *sql.Conn, id protocol.RoleID, role protocol.RoleProfile) (protocol.RoleProfile, error) {
	rows, err := db.QueryContext(ctx, "SELECT skill_id,name,description FROM role_skills WHERE role=?1 ORDER BY skill_id", id.String())
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	role.BotSkills = nil
	for rows.Next() {
		var summary protocol.RoleSkillSummary
		if err := rows.Scan(&summary.ID, &summary.Name, &summary.Description); err != nil {
			_ = rows.Close()
			return protocol.RoleProfile{}, err
		}
		role.BotSkills = append(role.BotSkills, summary)
	}
	if err := rows.Err(); err != nil {
		return protocol.RoleProfile{}, err
	}
	// Do not re-encode the role or copy any private skill payload into its body.
	if len(role.BotSkills) == 0 {
		_, err = db.ExecContext(ctx, "UPDATE roles SET body=CAST(json_remove(json_set(body,'$.revision',?2),'$.bot_skills') AS BLOB) WHERE id=?1", id.String(), role.Revision)
	} else {
		summaries, encodeErr := encode(role.BotSkills)
		if encodeErr != nil {
			return protocol.RoleProfile{}, encodeErr
		}
		_, err = db.ExecContext(ctx, "UPDATE roles SET body=CAST(json_set(body,'$.revision',?2,'$.bot_skills',json(?3)) AS BLOB) WHERE id=?1", id.String(), role.Revision, string(summaries))
	}
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	return role, nil
}
