package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestExplorationCallAndNudgeBranches(t *testing.T) {
	t.Parallel()
	// Deferred call_tool unwrapping.
	if exp, isRead := isExplorationCall(nil, canonical.ToolRequest{Name: "call_tool", Arguments: json.RawMessage(`{"name":"read_file"}`)}); !exp || !isRead {
		t.Fatalf("call_tool(read_file) = (%v, %v), want (true, true)", exp, isRead)
	}
	if exp, isRead := isExplorationCall(nil, canonical.ToolRequest{Name: "call_tool", Arguments: json.RawMessage(`{"name":"search_files"}`)}); !exp || isRead {
		t.Fatalf("call_tool(search_files) = (%v, %v), want (true, false)", exp, isRead)
	}
	if exp, _ := isExplorationCall(nil, canonical.ToolRequest{Name: "call_tool", Arguments: json.RawMessage(`{"name":"edit_file"}`)}); exp {
		t.Fatal("call_tool(edit_file) must not be classified as exploration")
	}

	// Plan mode forces read-only threshold and periodic repeat.
	x := &execution{
		tools: []Tool{objectTool("edit_file", false, false, nil)},
	}
	x.exploreStreak = exploreEditWarnAt
	if msg := exploreNudge(x, protocol.WorkModePlan); msg != "" {
		t.Fatalf("WorkModePlan should not nudge at edit threshold %d: %q", exploreEditWarnAt, msg)
	}
	x.exploreStreak = exploreReadOnlyWarnAt + exploreReadOnlyRepeatEvery
	if msg := exploreNudge(x, protocol.WorkModePlan); !strings.Contains(msg, "synthesize your findings") {
		t.Fatalf("expected repeat read-only nudge at streak %d, got %q", x.exploreStreak, msg)
	}
}
