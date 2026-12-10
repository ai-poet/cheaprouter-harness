package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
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

// ValidateRoleSkill normalizes, validates, and computes the canonical digest for a Bot-private skill.
func ValidateRoleSkill(skill protocol.RoleSkill) (protocol.RoleSkill, error) {
	skill.ID = strings.TrimSpace(skill.ID)
	skill.Name = strings.TrimSpace(skill.Name)
	skill.Description = strings.TrimSpace(skill.Description)
	if !validRoleSkillID(skill.ID) {
		return protocol.RoleSkill{}, invalid("bot skill id is invalid")
	}
	if skill.Origin != "" && skill.Origin != protocol.RoleSkillOriginPreinstalled && skill.Origin != protocol.RoleSkillOriginInstalled && skill.Origin != protocol.RoleSkillOriginCustom {
		return protocol.RoleSkill{}, invalid("bot skill origin is invalid")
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

func scanRoleSkill(scan func(dest ...any) error) (protocol.RoleSkill, error) {
	var skill protocol.RoleSkill
	var origin string
	var enabled int
	var rawSrc []byte
	if err := scan(&skill.ID, &skill.Name, &skill.Description, &skill.Content, &skill.Digest, &origin, &enabled, &rawSrc); err != nil {
		return protocol.RoleSkill{}, err
	}
	if origin == "" {
		origin = string(protocol.RoleSkillOriginPreinstalled)
	}
	skill.Origin = protocol.RoleSkillOrigin(origin)
	en := enabled != 0
	skill.Enabled = &en
	if len(rawSrc) > 0 {
		var src protocol.RoleSkillSource
		if err := json.Unmarshal(rawSrc, &src); err != nil {
			return protocol.RoleSkill{}, err
		}
		skill.Source = &src
	}
	return skill, nil
}

// ReadRoleSkills lists the owner's private skill payloads in skill ID order.
func ReadRoleSkills(ctx context.Context, db *sql.Conn, role protocol.RoleID) ([]protocol.RoleSkill, error) {
	if _, err := privateBotRole(ctx, db, role); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT skill_id,name,description,content,digest,origin,enabled,source FROM role_skills WHERE role=?1 ORDER BY skill_id", role.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	skills := []protocol.RoleSkill{}
	for rows.Next() {
		skill, err := scanRoleSkill(rows.Scan)
		if err != nil {
			return nil, err
		}
		skills = append(skills, skill)
	}
	return skills, rows.Err()
}

// ReadRoleSkill reads one private skill payload for the canonical owner's role.
func ReadRoleSkill(ctx context.Context, db *sql.Conn, role protocol.RoleID, skillID string) (*protocol.RoleSkill, error) {
	if _, err := privateBotRole(ctx, db, role); err != nil {
		return nil, err
	}
	skillID = strings.TrimSpace(skillID)
	if skillID == "" {
		return nil, nil
	}
	row := db.QueryRowContext(ctx, "SELECT skill_id,name,description,content,digest,origin,enabled,source FROM role_skills WHERE role=?1 AND skill_id=?2", role.String(), skillID)
	skill, err := scanRoleSkill(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &skill, nil
}

// ReadRoleSkillSummaries loads private skill metadata for canonical roles owned
// by the current authenticated user.
func ReadRoleSkillSummaries(ctx context.Context, db *sql.Conn, roleIDs []protocol.RoleID) (map[protocol.RoleID][]protocol.RoleSkillSummary, error) {
	result := make(map[protocol.RoleID][]protocol.RoleSkillSummary, len(roleIDs))
	if len(roleIDs) == 0 {
		return result, nil
	}
	placeholders := make([]string, 0, len(roleIDs))
	args := make([]any, 0, len(roleIDs))
	idByStr := make(map[string]protocol.RoleID, len(roleIDs))
	for _, id := range roleIDs {
		if id == (protocol.RoleID{}) {
			continue
		}
		s := id.String()
		if _, seen := idByStr[s]; seen {
			continue
		}
		if _, err := privateBotRole(ctx, db, id); err != nil {
			continue
		}
		idByStr[s] = id
		args = append(args, s)
		placeholders = append(placeholders, fmt.Sprintf("?%d", len(args)))
	}
	if len(args) == 0 {
		return result, nil
	}
	query := "SELECT role,skill_id,name,description,origin,enabled FROM role_skills WHERE role IN (" + strings.Join(placeholders, ",") + ") ORDER BY role ASC, skill_id ASC"
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var roleStr, origin string
		var enabled int
		var summary protocol.RoleSkillSummary
		if err := rows.Scan(&roleStr, &summary.ID, &summary.Name, &summary.Description, &origin, &enabled); err != nil {
			return nil, err
		}
		if origin == "" {
			origin = string(protocol.RoleSkillOriginPreinstalled)
		}
		summary.Origin = protocol.RoleSkillOrigin(origin)
		en := enabled != 0
		summary.Enabled = &en
		if rid, ok := idByStr[roleStr]; ok {
			result[rid] = append(result[rid], summary)
		}
	}
	return result, rows.Err()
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
	skill, err = ValidateRoleSkill(skill)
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
	if err := writeRoleSkill(ctx, db, role, skill, protocol.RoleSkillOriginInstalled); err != nil {
		return protocol.RoleProfile{}, err
	}
	return writeRoleSkillRevision(ctx, db, role, *current)
}

func writeRoleSkill(ctx context.Context, db *sql.Conn, role protocol.RoleID, skill protocol.RoleSkill, defaultOrigin protocol.RoleSkillOrigin) error {
	var rawSrc []byte
	if skill.Source != nil {
		var err error
		rawSrc, err = json.Marshal(skill.Source)
		if err != nil {
			return err
		}
	}
	explicitOrigin := string(skill.Origin)
	insertOrigin := explicitOrigin
	if insertOrigin == "" {
		insertOrigin = string(defaultOrigin)
	}
	enabled := 1
	if !skill.IsEnabled() {
		enabled = 0
	}
	_, err := db.ExecContext(ctx, `INSERT INTO role_skills(role,skill_id,name,description,content,digest,origin,enabled,source) VALUES(?1,?2,?3,?4,?5,?6,?7,?8,?9)
ON CONFLICT(role,skill_id) DO UPDATE SET name=excluded.name,description=excluded.description,content=excluded.content,digest=excluded.digest,origin=CASE WHEN ?10<>'' THEN ?10 ELSE role_skills.origin END,enabled=excluded.enabled,source=excluded.source`,
		role.String(), skill.ID, skill.Name, skill.Description, skill.Content, skill.Digest, insertOrigin, enabled, rawSrc, explicitOrigin)
	return err
}

// SetRoleSkillEnabled toggles an existing private skill's enabled state and
// advances the role's revision in the same Handle.Write callback.
func SetRoleSkillEnabled(ctx context.Context, db *sql.Conn, role protocol.RoleID, expected uint64, skillID string, enabled bool) (protocol.RoleProfile, error) {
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
	flag := 0
	if enabled {
		flag = 1
	}
	result, err := db.ExecContext(ctx, "UPDATE role_skills SET enabled=?1 WHERE role=?2 AND skill_id=?3", flag, role.String(), skillID)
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
	rows, err := db.QueryContext(ctx, "SELECT skill_id,name,description,origin,enabled FROM role_skills WHERE role=?1 ORDER BY skill_id", id.String())
	if err != nil {
		return protocol.RoleProfile{}, err
	}
	role.BotSkills = nil
	for rows.Next() {
		var summary protocol.RoleSkillSummary
		var origin string
		var enabled int
		if err := rows.Scan(&summary.ID, &summary.Name, &summary.Description, &origin, &enabled); err != nil {
			_ = rows.Close()
			return protocol.RoleProfile{}, err
		}
		if origin == "" {
			origin = string(protocol.RoleSkillOriginPreinstalled)
		}
		summary.Origin = protocol.RoleSkillOrigin(origin)
		en := enabled != 0
		summary.Enabled = &en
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
