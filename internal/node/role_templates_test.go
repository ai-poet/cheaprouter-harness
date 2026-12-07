package node

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/admission"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestInstallBotTemplate(t *testing.T) {
	node := nodeFixture(t)
	ctx := t.Context()
	list := func(caller protocol.NodeID) []protocol.RoleProfile {
		t.Helper()
		reply := dispatchFixture(t, node, caller, protocol.NewRequest(node.ID(), protocol.Command{Kind: "list_roles"}))
		if reply.Fault != nil {
			t.Fatal(reply.Fault)
		}
		return reply.Output.Data.([]protocol.RoleProfile)
	}
	request := func(key string) protocol.Request {
		return protocol.NewRequest(node.ID(), protocol.Command{Kind: "install_bot_template", Data: protocol.InstallBotTemplate{Key: key}})
	}
	install := func(caller protocol.NodeID, req protocol.Request) protocol.RoleProfile {
		t.Helper()
		reply := dispatchFixture(t, node, caller, req)
		if reply.Fault != nil || reply.Output.Kind != "role" {
			t.Fatalf("install returned %+v", reply)
		}
		switch value := reply.Output.Data.(type) {
		case protocol.RoleProfile:
			return value
		case *protocol.RoleProfile:
			return *value
		default:
			t.Fatalf("unexpected role payload %T", value)
			return protocol.RoleProfile{}
		}
	}
	previous := list(node.ID())
	first := request("explore")
	explore := install(node.ID(), first)
	if explore.ID == (protocol.RoleID{}) || explore.Revision != 1 || explore.Key != "explore-2" || !explore.ReadOnly ||
		explore.Name != "Explore" || explore.Instructions != protocol.ExploreRoleTemplate().Instructions || explore.Appearance == nil {
		t.Fatalf("unexpected installed Explore role: %+v", explore)
	}
	if replay := install(node.ID(), first); !reflect.DeepEqual(replay, explore) {
		t.Fatalf("replay changed the installed role: %+v", replay)
	}
	wire, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	outcome := commandFixture(t, node, protocol.Command{Kind: "inspect_request", Data: protocol.CommandInspectRequestPayload{
		ID: first.ID, Digest: admission.Digest(wire),
	}}).Data.(protocol.OutputRequestOutcomePayload).Outcome
	want := protocol.Result[protocol.Output, protocol.Fault]{Ok: &protocol.Output{Kind: "role", Data: explore}}
	if got, err := json.Marshal(outcome.Data); outcome.Kind != "completed" || err != nil {
		t.Fatalf("receipt = %+v, %v", outcome, err)
	} else if expected, err := json.Marshal(want); err != nil || string(got) != string(expected) {
		t.Fatalf("receipt = %s, want %s (%v)", got, expected, err)
	}
	second := install(node.ID(), request("explore"))
	if second.ID == explore.ID || second.Key != "explore-3" {
		t.Fatalf("new install did not get a fresh identity and key: %+v", second)
	}
	research := install(node.ID(), request("research"))
	if research.Key != "research-2" || !research.ReadOnly || len(research.Skills) != 0 || research.Instructions != protocol.ResearchRoleTemplate().Instructions {
		t.Fatalf("invalid standalone Research role: %+v", research)
	}
	assistant := install(node.ID(), request("assistant"))
	if assistant.Key != "assistant" || assistant.Name != "Assistant" || assistant.ReadOnly {
		t.Fatalf("unexpected Assistant role: %+v", assistant)
	}
	current := list(node.ID())
	if len(current) != len(previous)+4 {
		t.Fatalf("role count = %d, want %d", len(current), len(previous)+4)
	}
	for _, original := range previous {
		if !slices.ContainsFunc(current, func(role protocol.RoleProfile) bool { return reflect.DeepEqual(role, original) }) {
			t.Fatalf("install changed existing role %q", original.Key)
		}
	}
	var events int
	if err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		return db.QueryRowContext(ctx, `SELECT count(*) FROM events
			WHERE json_extract(body,'$.kind')='role_changed' AND json_extract(body,'$.data.id')=?1`, explore.ID.String()).Scan(&events)
	}); err != nil || events != 1 {
		t.Fatalf("published Explore changes = %d, %v", events, err)
	}

	invalid := request("missing-template")
	for range 2 {
		reply := dispatchFixture(t, node, node.ID(), invalid)
		if reply.Fault == nil || reply.Fault.Code != protocol.ErrorCodeInvalidRequest {
			t.Fatalf("unknown template returned %+v", reply)
		}
	}
	if got := list(node.ID()); !reflect.DeepEqual(got, current) {
		t.Fatal("unknown template changed the role catalog")
	}

	peer := protocol.NodeID{35}
	if err := node.profile.Store.Node.Write(ctx, func(db *sql.Conn) error {
		return store.PairLinkPeer(ctx, db, peer, link.DirectionController)
	}); err != nil {
		t.Fatal(err)
	}
	personal := install(peer, request("explore"))
	if personal.Key != "explore" || personal.ID == explore.ID {
		t.Fatalf("another user did not get their own key and identity: %+v", personal)
	}
	if got := list(peer); len(got) != 1 || !reflect.DeepEqual(got[0], personal) {
		t.Fatalf("another user's catalog = %+v, want only their own Bot", got)
	}
	if got := list(node.ID()); !reflect.DeepEqual(got, current) {
		t.Fatal("another user's install changed the local role catalog")
	}
}
