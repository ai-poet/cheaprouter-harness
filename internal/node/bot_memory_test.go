package node

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/admission"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestBotMemoryOwnerCommands(t *testing.T) {
	node := nodeFixture(t)
	request := func(kind string, data any) protocol.Request {
		return protocol.NewRequest(node.ID(), protocol.Command{Kind: kind, Data: data})
	}
	send := func(req protocol.Request) link.Response {
		t.Helper()
		return dispatchFixture(t, node, node.ID(), req)
	}
	installed := send(request("install_bot_template", protocol.InstallBotTemplate{Key: "assistant"}))
	role, ok := dispatchPayload[protocol.RoleProfile](installed.Output.Data)
	if installed.Fault != nil || !ok {
		t.Fatal(installed)
	}
	read := func() protocol.BotMemory {
		t.Helper()
		reply := send(request("read_bot_memory", protocol.ReadBotMemory{Role: role.ID}))
		note, ok := dispatchPayload[protocol.BotMemory](reply.Output.Data)
		if reply.Fault != nil || !ok || reply.Output.Kind != "bot_memory" {
			t.Fatal(reply)
		}
		return note
	}
	check := func(reply link.Response, revision uint64, undo bool) {
		t.Helper()
		want := protocol.BotMemoryRevision{Role: role.ID, Revision: revision, CanUndo: undo}
		got, ok := dispatchPayload[protocol.BotMemoryRevision](reply.Output.Data)
		if reply.Fault != nil || !ok || reply.Output.Kind != "bot_memory_revision" || got != want {
			t.Fatalf("receipt = %+v, want %+v", reply, want)
		}
	}
	if before := read(); before.Revision != 0 || before.Text != "" || before.CanUndo {
		t.Fatal(before)
	}
	const canary = "Notebook must not be stored in the request ledger."
	save := request("save_bot_memory", protocol.SaveBotMemory{Role: role.ID, ExpectedRevision: new(uint64), Text: new(canary)})
	check(send(save), 1, true)
	check(send(save), 1, true)
	if current := read(); current.Revision != 1 || current.Text != canary || !current.CanUndo {
		t.Fatal(current)
	}
	raw, err := json.Marshal(save)
	if err != nil {
		t.Fatal(err)
	}
	result := send(request("inspect_request", protocol.CommandInspectRequestPayload{ID: save.ID, Digest: admission.Digest(raw)}))
	outcome, ok := dispatchPayload[protocol.OutputRequestOutcomePayload](result.Output.Data)
	if !ok || outcome.Outcome.Kind != "completed" {
		t.Fatal(result)
	}
	var body, receipt string
	err = node.profile.Store.Node.Read(t.Context(), func(db *sql.Conn) error {
		return db.QueryRowContext(t.Context(), "SELECT body,result FROM requests WHERE id=?1", save.ID.String()).Scan(&body, &receipt)
	})
	if err != nil || !strings.HasPrefix(body, "credential-v1:") || strings.Contains(receipt, canary) || strings.Contains(receipt, `"text"`) {
		t.Fatalf("unexpected private receipt: %s %s (%v)", body, receipt, err)
	}
	stale := send(request("save_bot_memory", protocol.SaveBotMemory{Role: role.ID, ExpectedRevision: new(uint64), Text: new("stale")}))
	if stale.Fault == nil || stale.Fault.Code != protocol.ErrorCodeRevisionConflict {
		t.Fatal(stale)
	}
	undo := request("undo_bot_memory", protocol.UndoBotMemory{Role: role.ID, ExpectedRevision: new(uint64(1))})
	check(send(undo), 2, false)
	check(send(undo), 2, false)
	if current := read(); current.Revision != 2 || current.Text != "" || current.CanUndo {
		t.Fatal(current)
	}
	for _, req := range []protocol.Request{
		request("read_bot_memory", protocol.ReadBotMemory{Role: role.ID}),
		request("save_bot_memory", protocol.SaveBotMemory{Role: role.ID, ExpectedRevision: new(uint64(2)), Text: new("scoped")}),
		request("undo_bot_memory", protocol.UndoBotMemory{Role: role.ID, ExpectedRevision: new(uint64(2))}),
	} {
		scope := protocol.DefaultPluginContext()
		req.Plugin = &scope
		reply := send(req)
		if reply.Fault == nil || reply.Fault.Code != protocol.ErrorCodePermissionDenied {
			t.Fatalf("plugin %s: %v", req.Command.Kind, reply.Fault)
		}
	}
}
