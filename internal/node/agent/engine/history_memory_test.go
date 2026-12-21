package engine

import (
	"database/sql"
	"reflect"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
)

func TestCompactedReasoningHistory(t *testing.T) {
	f, x, _, _ := compactionFixture(t, &scriptedModel{})
	turn := x.inv.Run.Turn
	save := func(records ...canonical.Record) {
		t.Helper()
		if err := f.r.save(f.ctx, f.session.ID, records...); err != nil {
			t.Fatal(err)
		}
	}
	reply := func(text string) canonical.Record {
		sig := "signature-" + text
		msg := canonical.NewMessage(canonical.Assistant,
			canonical.Block{Kind: "thinking", Data: &canonical.Thinking{Text: "step", Signature: &sig}},
			canonical.Text(1, text))
		r := canonical.NewRecord(turn, "message", &msg, f.r.clock.Now())
		r.Provenance.Author = "assistant"
		return r
	}
	checkpoint := func(boundary canonical.Record) canonical.Record {
		summary := canonical.NewMessage(canonical.User, canonical.Text(0, "handoff"))
		return canonical.NewRecord(turn, "compaction", &canonical.Compaction{Boundary: boundary.ID, Summary: summary, Start: boundary.Created, End: boundary.Created}, f.r.clock.Now())
	}
	check := func(state store.AgentState, row int, want string) {
		t.Helper()
		m := state.Records[row].Message()
		block := m.Content[0].Data.(*canonical.Thinking)
		if block.Text != "step" {
			t.Fatalf("lost thinking text at record %d", row)
		}
		if want == "" {
			if block.Signature != nil {
				t.Fatalf("retained superseded signature at record %d", row)
			}
		} else if block.Signature == nil || *block.Signature != want {
			t.Fatalf("lost replay signature at record %d", row)
		}
	}
	old, tail := reply("old"), reply("tail")
	save(old, tail)
	before := f.state()
	save(checkpoint(old), reply("new"))
	reload := func(previous store.AgentState) store.AgentState {
		t.Helper()
		state, err := f.r.reload(f.ctx, f.session.ID, previous)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	warm := reload(before)
	check(before, 1, "signature-old")
	check(warm, 1, "")
	check(warm, 2, "signature-tail")
	check(warm, 4, "signature-new")
	cold := f.state()
	if !reflect.DeepEqual(cold.Records, warm.Records) {
		t.Fatal("cold load differs from incremental compaction")
	}
	var full store.AgentState
	if err := f.db.Node.Read(f.ctx, func(db *sql.Conn) error {
		var err error
		full, _, err = store.ExtendAgentState(f.ctx, db, f.session.ID, warm)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(full, 1, "signature-old")
	if full.HistoryBytes != cold.HistoryBytes || contextTokens(full.Records) != contextTokens(cold.Records) {
		t.Fatal("compaction changed history accounting")
	}
	if !reflect.DeepEqual(model.Answered(model.VisibleRecords(full.Records)), model.Answered(model.VisibleRecords(cold.Records))) {
		t.Fatal("compaction changed model replay")
	}
	save(checkpoint(tail))
	next := reload(cold)
	check(cold, 2, "signature-tail")
	check(next, 2, "")
	check(next, 4, "signature-new")
	// A retreating boundary makes the previously covered tail visible again.
	save(checkpoint(old))
	check(reload(next), 2, "signature-tail")
	check(f.state(), 2, "signature-tail")
	save(checkpoint(tail))
	check(f.state(), 2, "")
	if err := f.r.save(f.ctx, f.session.ID, checkpoint(reply("missing"))); err == nil {
		t.Fatal("accepted a checkpoint outside the session")
	}
	check(f.state(), 2, "")
	save(checkpoint(before.Records[0]))
	check(f.state(), 1, "signature-old")
}
