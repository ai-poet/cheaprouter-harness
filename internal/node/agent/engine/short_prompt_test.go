package engine

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestShortAnswerTitlePolicy(t *testing.T) {
	t.Parallel()
	m := &scriptedModel{scripts: []script{
		response(text("Hello!"), finish()), response(text("Saturday."), finish()),
		response(call("rename", "set_session_title", `{"title":"Calendar"}`), finish()), response(text("Renamed."), finish()),
	}}
	f := newFixture(t, m)
	f.start()
	for _, question := range []string{"Hello", "What day of the week is it?"} {
		f.waitRun(f.submit(question), protocol.ConversationStatusCompleted)
	}
	if m.count() != 2 || f.state().Context.Title != nil {
		t.Fatal("a direct answer should keep the local display fallback")
	}
	for _, c := range m.calls {
		if strings.Count(promptText(c), "Never call set_session_title alone unless explicitly requested") != 1 {
			t.Fatal("automatic title policy missing or duplicated")
		}
	}
	if !reflect.DeepEqual(m.calls[0].Tools, m.calls[1].Tools) {
		t.Fatal("renaming policy changed declarations")
	}
	f.waitRun(f.submit("Rename this session to Calendar."), protocol.ConversationStatusCompleted)
	if title := f.state().Context.Title; title == nil || *title != "Calendar" || m.count() != 4 {
		t.Fatal("explicit rename unavailable")
	}
}

func TestSkillDeclarationDoesNotDuplicateCatalog(t *testing.T) {
	t.Parallel()
	r, x := builtinsFixture(t)
	tool := findTool(r.skillTools(x), "load_skill")
	if tool == nil || bytes.Contains(tool.SchemaJSON, []byte(`"enum"`)) || bytes.Contains(tool.SchemaJSON, []byte("builtin:image-generation")) {
		t.Fatal("missing load_skill or dynamic catalog in its schema")
	}
	for _, key := range []string{"builtin:image-generation", "wrong:inspect", "builtin:unknown", "", "builtin:../inspect"} {
		args, _ := json.Marshal(map[string]string{"skill": key})
		result := tool.Execute(x.ctx, canonical.ToolRequest{ID: "fixture", Name: "load_skill", Arguments: args})
		if (result.Failure == nil) != (key == "builtin:image-generation") {
			t.Fatalf("unexpected skill validation for %q: %v", key, result.Failure)
		}
	}
}

func TestDelegationGuidanceAndDeferredDiscovery(t *testing.T) {
	t.Parallel()
	r, x := builtinsFixture(t)
	x.inv.Turn.Config.Mode = protocol.WorkModeCode
	tools := r.delegationTools(x)
	for _, test := range []struct{ name, query, restriction string }{
		{"spawn_agent", "delegate", "only when authorized"},
		{"guide_agent", "guidance", "Cannot restart queued or stopping children"},
		{"wait_agent", "pending", "or poll pending receipts or running background children"},
		{"list_subagents", "stop_reason", "without an explicit request"},
	} {
		selected := builtinMatches(tools, "select:"+test.name, 1)
		if len(selected) != 1 || !strings.Contains(selected[0].Definition.Description, test.restriction) {
			t.Errorf("missing deferred tool or restriction: %s", test.name)
		}
		if findTool(builtinMatches(tools, test.query, 8), test.name) == nil {
			t.Errorf("%q did not find %s", test.query, test.name)
		}
	}
}
