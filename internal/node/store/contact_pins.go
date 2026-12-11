package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// DefaultBotContactID identifies the built-in default Bot contact when present.
const DefaultBotContactID = "default"

// NormalizeContactKey canonicalizes a contact key ("role:<uuid>", "team:<uuid>",
// "team:default", or "bot:<id>"). It returns "" for unrecognized values.
func NormalizeContactKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	kind, id, ok := strings.Cut(s, ":")
	if !ok {
		return ""
	}
	id = strings.TrimSpace(id)
	switch kind {
	case "role":
		parsed, err := protocol.ParseRoleID(id)
		if err != nil || parsed == (protocol.RoleID{}) {
			return ""
		}
		return "role:" + parsed.String()
	case "team":
		if id == DefaultTeamContactID {
			return DefaultGroupContactKey
		}
		parsed, err := protocol.ParseTeamID(id)
		if err != nil || parsed == (protocol.TeamID{}) {
			return ""
		}
		return "team:" + parsed.String()
	case "bot":
		if !validBotContactID(id) {
			return ""
		}
		return "bot:" + id
	default:
		return ""
	}
}

func validBotContactID(id string) bool {
	return id != "" && len(id) <= 64 && !strings.Contains(id, ":") &&
		strings.IndexFunc(id, unicode.IsSpace) < 0 && !strings.ContainsFunc(id, unicode.IsControl)
}

// ReadPinnedContacts returns a copy of all pinned contact keys mapped to their
// pin timestamp (Unix milliseconds) for the current authenticated user.
func ReadPinnedContacts(ctx context.Context, db *sql.Conn) (map[string]int64, error) {
	user, err := CurrentUser(ctx, db)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx,
		"SELECT contact,pinned_at_ms FROM pinned_contacts WHERE user=?1 ORDER BY pinned_at_ms DESC, contact ASC",
		user.ID.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pinned := make(map[string]int64)
	for rows.Next() {
		var key string
		var ts int64
		if err := rows.Scan(&key, &ts); err != nil {
			return nil, err
		}
		pinned[key] = ts
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pinned, nil
}

// IsContactPinned reports whether target is pinned for the current user and
// returns its pin timestamp in Unix milliseconds.
func IsContactPinned(ctx context.Context, db *sql.Conn, target string) (int64, bool, error) {
	key := NormalizeContactKey(target)
	if key == "" {
		return 0, false, invalid("invalid contact key")
	}
	user, err := CurrentUser(ctx, db)
	if err != nil {
		return 0, false, err
	}
	var ts int64
	err = db.QueryRowContext(ctx,
		"SELECT pinned_at_ms FROM pinned_contacts WHERE user=?1 AND contact=?2",
		user.ID.String(), key).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return ts, true, nil
}

// SetContactPinned pins or unpins a Bot or Group contact for the current user.
func SetContactPinned(ctx context.Context, db *sql.Conn, target string, pinned bool, now time.Time) (map[string]int64, error) {
	key := NormalizeContactKey(target)
	if key == "" {
		return nil, invalid("invalid contact key")
	}
	user, err := CurrentUser(ctx, db)
	if err != nil {
		return nil, err
	}
	if pinned {
		ts := now.UnixMilli()
		if now.IsZero() || ts <= 0 {
			ts = time.Now().UnixMilli()
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO pinned_contacts(user,contact,pinned_at_ms) VALUES(?1,?2,?3)
ON CONFLICT(user,contact) DO UPDATE SET pinned_at_ms=excluded.pinned_at_ms`,
			user.ID.String(), key, ts); err != nil {
			return nil, err
		}
	} else {
		if _, err := db.ExecContext(ctx,
			"DELETE FROM pinned_contacts WHERE user=?1 AND contact=?2",
			user.ID.String(), key); err != nil {
			return nil, err
		}
	}
	return ReadPinnedContacts(ctx, db)
}

func deletePinnedContact(ctx context.Context, db *sql.Conn, contact string) error {
	key := NormalizeContactKey(contact)
	if key == "" {
		return nil
	}
	user, err := CurrentUser(ctx, db)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "DELETE FROM pinned_contacts WHERE user=?1 AND contact=?2", user.ID.String(), key)
	return err
}
