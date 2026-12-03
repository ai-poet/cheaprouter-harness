package node

import (
	"context"
	"database/sql"

	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// Only direct local owner reads may overlay secret fields. Store projections
// remain redacted for durable events, receipts and plugin consumers.
func (node *Node) connectorConnections(ctx context.Context, includeSecrets bool) ([]protocol.PluginConnectorConnection, error) {
	var values []protocol.PluginConnectorConnection
	err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		var err error
		values, err = store.Connections(ctx, db)
		return err
	})
	if err != nil {
		return nil, err
	}
	for index, value := range values {
		var previous store.ConnectorRecord
		var capture store.ConnectorLoginCapture
		err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
			var err error
			previous, err = store.ReadConnectorRecord(ctx, db, value.ID)
			if err == nil {
				if includeSecrets && previous.Revision == value.Revision && len(previous.Secrets) != 0 {
					if value.Fields == nil {
						value.Fields = map[string]string{}
					}
					for name, secret := range previous.Secrets {
						value.Fields[name] = secret.Expose()
					}
					values[index] = value
				}
				capture, err = store.PrepareConnectorConsent(ctx, db, value.ID, value.Revision)
			}
			return err
		})
		if err != nil {
			continue
		}
		if err := node.captureConnectorTargets(ctx, &capture); err != nil {
			if previous.Bound != nil {
				values[index] = store.ProjectConnectorConsent(value, previous.Bound, nil)
			}
			continue
		}
		values[index] = store.ProjectConnectorConsent(value, previous.Bound, capture.Record.Bound)
	}
	return values, nil
}
