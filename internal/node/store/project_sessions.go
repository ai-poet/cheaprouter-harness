package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// MaxProjectSessions bounds the number of summaries read in a single snapshot.
const MaxProjectSessions = 32

// CheckPresentProjectAccess requires an existing, non-removed project in addition to its ACL.
func CheckPresentProjectAccess(ctx context.Context, db *sql.Conn, project protocol.ProjectID, manage bool) error {
	if err := CheckProjectAccess(ctx, db, project, manage); err != nil {
		return err
	}
	var present bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects p WHERE p.id=?1
		AND NOT EXISTS(SELECT 1 FROM removed_projects WHERE project=p.id))`, project.String()).Scan(&present)
	if err == nil && !present {
		return fault(protocol.ErrorCodeNotFound, "project does not exist on this Node")
	}
	return err
}

// CheckPresentSessionAccess requires an existing, non-removed session in addition to its ACL.
func CheckPresentSessionAccess(ctx context.Context, db *sql.Conn, session protocol.SessionID) error {
	if err := CheckSessionAccess(ctx, db, session); err != nil {
		return err
	}
	return requireSession(ctx, db, session)
}

// ProjectSessionSummary is a top-level project conversation and a bounded
// excerpt of the latest public assistant reply.
type ProjectSessionSummary struct {
	Session protocol.Session
	Reply   string
}

// ListProjectSessions lists accessible, non-removed top-level conversations
// in descending creation order from the caller's snapshot.
func ListProjectSessions(ctx context.Context, db *sql.Conn, project protocol.ProjectID, limit int) ([]ProjectSessionSummary, error) {
	if project == (protocol.ProjectID{}) || limit < 1 || limit > MaxProjectSessions {
		return nil, invalid("project session list requires a project and a limit of 1 to 32")
	}
	if err := CheckPresentProjectAccess(ctx, db, project, false); err != nil {
		return nil, err
	}
	user, err := CurrentUser(ctx, db)
	if err != nil {
		return nil, err
	}
	ids, err := readTexts(ctx, db, `SELECT s.id FROM sessions s LEFT JOIN projects p ON p.id=s.project
		WHERE s.project=?1 AND s.state!='removed' AND (`+sessionAccessPredicate+`)
		AND NOT EXISTS(SELECT 1 FROM agent_delegations d JOIN turns t ON t.id=d.turn WHERE t.session=s.id)
		ORDER BY s.rowid DESC LIMIT ?3`, project.String(), user.ID.String(), limit)
	if err != nil {
		return nil, err
	}
	values := make([]ProjectSessionSummary, 0, len(ids))
	for _, raw := range ids {
		id, err := protocol.ParseSessionID(raw)
		if err != nil {
			return nil, err
		}
		session, err := ReadSession(ctx, db, id)
		if err != nil {
			return nil, err
		}
		var reply string
		err = db.QueryRowContext(ctx, `SELECT substr(json_extract(part.value,'$.text'),1,512)
			FROM conversation_events h JOIN agent_events e ON e.sequence=h.sequence
			CROSS JOIN json_each(e.body,'$.content') part
			WHERE h.session=?1 AND json_extract(e.body,'$.provenance.author')='assistant'
			AND json_extract(e.body,'$.role')='assistant' AND `+visibleCanonical+`
			AND json_extract(part.value,'$.type')='text'
			AND length(trim(json_extract(part.value,'$.text')))>0
			ORDER BY h.sequence DESC,part.key ASC LIMIT 1`, id.String()).Scan(&reply)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		values = append(values, ProjectSessionSummary{Session: session, Reply: reply})
	}
	return values, nil
}
