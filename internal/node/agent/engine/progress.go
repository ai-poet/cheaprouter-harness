package engine

import (
	"encoding/json"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
)

// PlanReceiptKey marks a snapshot validated by the native progress operation.
const PlanReceiptKey = "sailry.plan_recorded"

func isPlanTool(name string) bool {
	return name == "update_plan" || name == operations.Alias("progress", "update_plan")
}

// The call already carries the full snapshot. Keep the verified plan in
// turn context, and acknowledge it once instead of echoing it a third time.
// Only touch detached model copies of new receipts: replay of earlier calls
// must keep its original prefix, and the store still needs the full result.
func projectPlanReceipts(records []canonical.Record) {
	for i := range records {
		if records[i].Provenance.Author != "tool" {
			continue
		}
		m := records[i].Message()
		if m == nil || m.Role != canonical.User {
			continue
		}
		for _, block := range m.Content {
			res, ok := block.Data.(*canonical.ToolResponse)
			if !ok || res == nil || res.Meta == nil || !isPlanTool(res.Name) ||
				res.Status != canonical.ToolSuccess || res.Format != canonical.JSON ||
				string((*res.Meta)[PlanReceiptKey]) != "true" || len(res.Attachments) != 0 || len(res.Result.Assets) != 0 {
				continue
			}
			res.Result.Value = json.RawMessage(`{"recorded":true}`)
		}
	}
}
