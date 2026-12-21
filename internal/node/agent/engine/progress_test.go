package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/output"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestNativePlanReceiptReplay(t *testing.T) {
	t.Parallel()
	call := canonical.ToolRequest{ID: "plan", Name: operations.Alias("progress", "update_plan"), Arguments: json.RawMessage(`{"title":null,"steps":[{"description":"Keep this step","state":"in_progress"}]}`)}
	result := ToolResult{Value: map[string]any{"progress": call.Arguments}, Meta: &map[string]json.RawMessage{PlanReceiptKey: json.RawMessage(`true`)}}
	block := responseBlock(0, call, result)
	record := canonical.NewRecord(protocol.NewTurnID(), "message", canonical.NewMessage(canonical.User, block), time.Time{})
	record.Provenance.Author = "tool"
	data, err := json.Marshal([]canonical.Record{record})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"new", "legacy", "failed", "other"} {
		var records []canonical.Record
		if err := json.Unmarshal(data, &records); err != nil {
			t.Fatal(err)
		}
		r := records[0].Message().Content[0].Data.(*canonical.ToolResponse)
		switch test {
		case "legacy":
			r.Meta = nil
		case "failed":
			r.Status = canonical.ToolErrorStatus
		case "other":
			r.Name = "other"
		}
		projected := new(output.Cache).Project(records)
		projectPlanReceipts(projected)
		if !strings.Contains(string(r.Result.Value), "Keep this step") {
			t.Fatal("projection mutated canonical plan")
		}
		r = projected[0].Message().Content[0].Data.(*canonical.ToolResponse)
		if (string(r.Result.Value) == `{"recorded":true}`) != (test == "new") {
			t.Errorf("unexpected plan projection for %s", test)
		}
	}
}
