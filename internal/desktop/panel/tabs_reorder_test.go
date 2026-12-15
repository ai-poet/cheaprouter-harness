package panel

import (
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
)

func TestMoveTab(t *testing.T) {
	s := New(&viewmodel.Workspace{})
	a, b, c := Tab{Terminal, "1"}, Tab{Browser, "2"}, Tab{Terminal, "3"}
	s.Tabs, s.Active = []Tab{a, b, c}, b
	s.MoveTab(c, a, false)
	if want := []Tab{c, a, b}; !slices.Equal(s.Tabs, want) || s.Active != b {
		t.Fatalf("move c before a: %v active %v", s.Tabs, s.Active)
	}
	s.MoveTab(c, b, true)
	if want := []Tab{a, b, c}; !slices.Equal(s.Tabs, want) {
		t.Fatalf("move c after b: %v", s.Tabs)
	}
	s.MoveTab(a, a, true)
	s.MoveTab(a, Tab{Terminal, "missing"}, true)
	if want := []Tab{a, b, c}; !slices.Equal(s.Tabs, want) {
		t.Fatalf("no-op moves changed order: %v", s.Tabs)
	}
}
