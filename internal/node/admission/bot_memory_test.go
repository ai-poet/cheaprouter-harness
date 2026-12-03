package admission_test

import (
	"errors"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/admission"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestBotMemoryAdmission(t *testing.T) {
	bot, other := protocol.NewRoleID(), protocol.NewRoleID()
	for _, test := range []struct {
		name                 string
		executing, requested protocol.RoleID
		plugin, allow        bool
	}{
		{"own turn", bot, bot, false, true},
		{"cross Bot read", bot, other, false, false},
		{"cross Bot write", bot, other, false, false},
		{"plugin scope", bot, bot, true, false},
		{"parent writing for child", protocol.RoleID{}, bot, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := admission.AuthorizeBotMemoryTurn(test.executing, test.requested, test.plugin)
			if test.allow {
				if err != nil {
					t.Fatal(err)
				}
			} else if fault, ok := errors.AsType[*protocol.Fault](err); !ok || fault.Code != protocol.ErrorCodePermissionDenied {
				t.Fatalf("expected permission_denied, got %v", err)
			}
		})
	}
}
