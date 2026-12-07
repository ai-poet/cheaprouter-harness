package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// PublishModuleNotification writes an unkeyed notice for the authenticated
// user. A native module is not an installed package and does not claim one.
func PublishModuleNotification(ctx context.Context, db *sql.Conn, draft protocol.NotificationDraft, now time.Time) (protocol.NotificationNotice, error) {
	switch draft.Kind {
	case protocol.NotificationKindInfo, protocol.NotificationKindSuccess, protocol.NotificationKindWarning, protocol.NotificationKindError:
	default:
		return protocol.NotificationNotice{}, invalid("invalid notification kind")
	}
	if err := validateNotificationDraft(ctx, db, draft, CheckPresentSessionAccess); err != nil {
		return protocol.NotificationNotice{}, err
	}
	return insertNotice(ctx, db, "", draft, now.UnixMilli())
}
