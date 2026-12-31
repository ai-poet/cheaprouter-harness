package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestEventAudiencesRetainCursorsAndRecheckProjectAccess(t *testing.T) {
	t.Parallel()
	_, node, storage := schemaFixture(t)
	ctx := t.Context()
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		owner, err := LocalUser(ctx, db)
		if err != nil {
			return err
		}
		other, err := CreateUser(ctx, db, "Event recipient")
		if err != nil {
			return err
		}
		owned, recipient := WithUser(ctx, owner), WithUser(ctx, other)
		create := func(visibility protocol.ProjectVisibility) (protocol.Project, protocol.Session, error) {
			draft := protocol.DefaultProjectsDraft()
			draft.Name, draft.Path, draft.Visibility = "Event project", t.TempDir(), visibility
			out, _, err := createProject(owned, db, owner.ID, draft, PreparedPaths{Path: draft.Path})
			if err != nil {
				return protocol.Project{}, protocol.Session{}, err
			}
			project := out.Data.(protocol.Project)
			config := protocol.DefaultSessionConfig()
			config.Provider, config.Model = protocol.NewProviderID(), "fixture"
			config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionProject
			out, _, err = createSession(owned, db, node, t.TempDir(), protocol.CommandCreateSessionPayload{Project: &project.ID, Config: &config})
			if err != nil {
				return project, protocol.Session{}, err
			}
			return project, out.Data.(protocol.Session), nil
		}
		_, private, err := create(protocol.ProjectVisibilityPrivate)
		if err != nil {
			return err
		}
		project, shared, err := create(protocol.ProjectVisibilityShared)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(protocol.Event{Kind: "session_changed", Data: shared})
		if err != nil {
			return err
		}
		var decoded protocol.Event
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			return err
		}
		wantAudience := eventAudience{Kind: "project", Owner: &owner.ID, Project: &project.ID, Shared: true}
		for _, event := range []protocol.Event{{Kind: "session_changed", Data: shared}, {Kind: "session_changed", Data: &shared}, decoded} {
			got, err := captureEventAudience(owned, db, event)
			if err != nil || !reflect.DeepEqual(got, wantAudience) {
				return fmt.Errorf("session_changed audience for %T = %+v, want %+v: %v", event.Data, got, wantAudience, err)
			}
		}
		events, err := RecordEvents(owned, db, node, []protocol.Event{
			{Kind: "plugin_values_changed", Data: protocol.EventPluginValuesChangedPayload{Name: "personal"}},
			{Kind: "plugin_values_changed", Data: &protocol.EventPluginValuesChangedPayload{Name: "shared", Project: &project.ID}},
			{Kind: "sessions_reordered", Data: []protocol.SessionID{private.ID, shared.ID}},
			{Kind: "knowledge_collections_changed"},
		})
		if err != nil {
			return err
		}
		through, page, err := EventPage(recipient, db, node, 0, 0)
		if err != nil {
			return err
		}
		if len(page) != 4 || through != events[3].Cursor || page[0].Event.Kind != "cursor" || page[1].Event.Kind != "plugin_values_changed" || page[3].Event.Kind != "projection_invalidated" {
			return fmt.Errorf("incorrect filtered event page: %+v", page)
		}
		for index := range page {
			if page[index].Cursor != events[index].Cursor {
				return fmt.Errorf("filtered event cursor is discontinuous")
			}
		}
		ids := page[2].Event.Data.([]protocol.SessionID)
		if len(ids) != 1 || ids[0] != shared.ID {
			return fmt.Errorf("mixed audience batch leaked private identifiers: %v", ids)
		}
		if _, err = db.ExecContext(ctx, "UPDATE projects SET visibility='private' WHERE id=?1", project.ID.String()); err != nil {
			return err
		}
		buffered, err := RefreshEventAccess(recipient, db, page[1])
		if err != nil || buffered.Cursor != page[1].Cursor || buffered.Event.Kind != "cursor" {
			return fmt.Errorf("buffered shared event survived revocation: %+v: %v", buffered, err)
		}
		if err = retainResourceAudience(owned, db, "session", private.ID.String()); err != nil {
			return err
		}
		if _, err = db.ExecContext(ctx, "UPDATE sessions SET state='removed' WHERE id=?1", private.ID.String()); err != nil {
			return err
		}
		removed, err := RecordEvents(owned, db, node, []protocol.Event{{Kind: "sessions_removed", Data: []protocol.SessionID{private.ID}}})
		if err != nil {
			return err
		}
		filtered, err := RefreshEventAccess(recipient, db, removed[0])
		if err != nil || filtered.Event.Kind != "cursor" {
			return fmt.Errorf("private deletion leaked: %+v: %v", filtered, err)
		}
		if _, err = MergeIdentityUsers(ctx, db, owner.ID, other.ID); err != nil {
			return err
		}
		retained, err := RefreshEventAccess(recipient, db, page[1])
		if err != nil || retained.Event.Kind != "plugin_values_changed" {
			return fmt.Errorf("merged owner lost historical project audience: %+v: %v", retained, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTelemetryEventsFollowMachineAdministrators(t *testing.T) {
	_, node, storage := schemaFixture(t)
	ctx := t.Context()
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		other, err := CreateUser(ctx, db, "Second administrator")
		if err != nil {
			return err
		}
		current, err := ReadTelemetry(ctx, db)
		if err != nil {
			return err
		}
		recipient := WithUser(ctx, other)
		_, changes, err := saveTelemetry(recipient, db, protocol.TelemetryUpdate{Revision: current.Revision, Errors: !current.Errors})
		if err != nil {
			return err
		}
		events, err := RecordEvents(recipient, db, node, changes)
		if err != nil {
			return err
		}
		for _, user := range []context.Context{ctx, recipient} {
			got, err := RefreshEventAccess(user, db, events[0])
			if err != nil || got.Event.Kind != "telemetry_settings_changed" {
				return fmt.Errorf("administrator missed consent event: %+v: %v", got, err)
			}
		}
		if err := SetUserAdministrator(ctx, db, other.ID, false); err != nil {
			return err
		}
		got, err := RefreshEventAccess(recipient, db, events[0])
		if err != nil || got.Event.Kind != "cursor" {
			return fmt.Errorf("former administrator retained access: %+v: %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEventCursorTracksLastCommittedRow(t *testing.T) {
	_, _, storage := schemaFixture(t)
	ctx := t.Context()
	if err := storage.Node.Write(ctx, func(db *sql.Conn) error {
		for _, step := range []struct {
			query string
			want  uint64
		}{
			{"DELETE FROM events", 0},
			{"INSERT INTO events(cursor,body) VALUES(81,'{}'),(12,'{}'),(58,'{}')", 81},
			{"DELETE FROM events WHERE cursor=81", 58},
		} {
			if _, err := db.ExecContext(ctx, step.query); err != nil {
				return err
			}
			got, err := EventCursor(ctx, db)
			if err != nil {
				return err
			}
			if got != step.want {
				return fmt.Errorf("event cursor %d, want %d", got, step.want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
