package store

import (
	"context"
	"database/sql"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const sessionAssociationColumns = "namespace,kind,identity,bot,team,directory"

func insertSessionAssociation(ctx context.Context, db *sql.Conn, session protocol.SessionID, association protocol.ConversationAssociation) error {
	var bot, team any
	if association.Bot != nil {
		bot = association.Bot.String()
	}
	if association.Team != nil {
		team = association.Team.String()
	}
	// A wire request may carry RequestedDirectory, but cannot bind a directory.
	_, err := db.ExecContext(ctx, "INSERT INTO session_associations(session,"+sessionAssociationColumns+") VALUES(?1,?2,?3,?4,?5,?6,NULLIF(?7,''))",
		session.String(), association.Namespace, association.Kind, association.ID, bot, team, association.Directory)
	return err
}

func scanSessionAssociation(row interface{ Scan(...any) error }, leading ...any) (*protocol.ConversationAssociation, error) {
	var association protocol.ConversationAssociation
	var bot, team, directory sql.NullString
	if err := row.Scan(append(leading, &association.Namespace, &association.Kind, &association.ID, &bot, &team, &directory)...); err != nil {
		return nil, err
	}
	if bot.Valid {
		id, err := protocol.ParseRoleID(bot.String)
		if err != nil {
			return nil, err
		}
		association.Bot = &id
	}
	if team.Valid {
		id, err := protocol.ParseTeamID(team.String)
		if err != nil {
			return nil, err
		}
		association.Team = &id
	}
	association.Directory = directory.String
	return &association, nil
}
