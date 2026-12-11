package prompt

import (
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestSmartAndUnknownPermissionPolicy(t *testing.T) {
	t.Parallel()

	if got := Policy(protocol.WorkModePlan, protocol.PermissionSmart, false); got != text("plan") {
		t.Fatal("planning turn under PermissionSmart must keep plan-only policy")
	}
	smart := Policy(protocol.WorkModeCode, protocol.PermissionSmart, false)
	if !strings.Contains(smart, "Smart permission") || !strings.Contains(smart, "Windows retains") {
		t.Fatalf("unexpected Smart policy text: %q", smart)
	}
	// Unknown future enum must fail closed to Ask policy rather than panic or escalate.
	if got := Policy(protocol.WorkModeCode, protocol.Permission("future_mode"), false); got != text("ask") {
		t.Fatalf("unknown permission policy = %q, want ask policy", got)
	}
}
