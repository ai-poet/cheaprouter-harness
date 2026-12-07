package node

import (
	"context"
	"database/sql"

	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func botMemoryMutation(ctx context.Context, db *sql.Conn, command protocol.Command) (protocol.Output, error) {
	var note protocol.BotMemory
	var err error
	switch data := command.Data.(type) {
	case *protocol.SaveBotMemory:
		if data.ExpectedRevision == nil || data.Text == nil {
			return protocol.Output{}, invalidBotMemoryMutation()
		}
		note, err = store.SaveBotMemory(ctx, db, data.Role, *data.ExpectedRevision, *data.Text)
	case *protocol.UndoBotMemory:
		if data.ExpectedRevision == nil {
			return protocol.Output{}, invalidBotMemoryMutation()
		}
		note, err = store.UndoBotMemory(ctx, db, data.Role, *data.ExpectedRevision)
	default:
		return protocol.Output{}, invalidBotMemoryMutation()
	}
	return protocol.Output{Kind: "bot_memory_revision", Data: note.Receipt()}, err
}

func invalidBotMemoryMutation() error {
	return &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "invalid Bot memory mutation"}
}
