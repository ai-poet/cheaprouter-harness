package store

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func installBotTemplate(ctx context.Context, db *sql.Conn, key string) (protocol.RoleProfile, error) {
	for _, draft := range protocol.BotTemplates() {
		if draft.Key != key {
			continue
		}
		roles, err := ReadRoles(ctx, db)
		if err != nil {
			return protocol.RoleProfile{}, err
		}
		return saveRole(ctx, db, newTemplateRole(draft, roles), 0, key, nil)
	}
	return protocol.RoleProfile{}, invalid("unknown Bot template")
}

// Allocate the first available personal key in the installation transaction.
// Built-in roles also occupy keys.
func newTemplateRole(draft protocol.RoleProfile, roles []protocol.RoleProfile) protocol.RoleProfile {
	key := draft.Key
	used := make(map[string]bool, len(roles))
	for _, role := range roles {
		used[role.Key] = true
	}
	for suffix := 2; used[draft.Key]; suffix++ {
		draft.Key = key + "-" + strconv.Itoa(suffix)
	}
	draft.ID = protocol.NewRoleID()
	return draft
}
