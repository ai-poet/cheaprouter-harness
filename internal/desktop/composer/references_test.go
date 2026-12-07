package composer_test

import (
	"encoding/json"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

// Rows of the @ picker come from independent owners: the files, ssh and
// databases pages, the plugins, skills, sessions and agents. Their IDs are
// only unique within their own source, so a files row and a same-named
// plugin can share the bare ID "notes". A row's framework identity covers
// its Source, Kind and ID, so the two never share one state: with a shared
// key the Tester panics on the duplicate, and a running app would leak one
// row's pointer, selection and scrolling to the other.
func TestReferencePickerKeepsSameIDRowsDistinct(t *testing.T) {
	file := composer.Reference{ID: "notes", Source: "files", Kind: composer.File, Label: "notes", Icon: icons.File}
	plugin := composer.Reference{ID: "notes", Source: "plugins", Kind: composer.Plugin, Label: "Notes plugin", Icon: icons.Puzzle}

	// open draws the composer over the two colliding rows and opens the @
	// picker; reaching a drawn frame already proves the rows took no shared
	// key (the Tester panics on a duplicate).
	open := func(t *testing.T) (*ui.Tester, *composer.State) {
		t.Helper()
		state := composer.New(preview.DemoModel)
		tt := trayOf(state, &owner{}, "en", func() *composer.Context {
			return &composer.Context{References: []composer.Reference{file, plugin}, Activity: composer.Activity{Connected: true}}
		})
		if err := tt.Click(i18n.In("en", "composer")); err != nil {
			t.Fatal(err)
		}
		tt.Type("@")
		tt.Frame()
		return tt, state
	}

	t.Run("both rows show at once", func(t *testing.T) {
		tt, _ := open(t)
		if _, ok := tt.AccessByRole(ui.RoleOption, "notes"); !ok {
			t.Fatalf("the files row is missing: %q", tt.Texts())
		}
		if _, ok := tt.AccessByRole(ui.RoleOption, "Notes plugin"); !ok {
			t.Fatalf("the plugin row is missing: %q", tt.Texts())
		}
		options := 0
		for _, info := range tt.AccessAll() {
			if info.Role == ui.RoleOption {
				options++
			}
		}
		if options != 2 {
			t.Fatalf("want two distinct option rows, got %d: %q", options, tt.Texts())
		}
	})

	t.Run("each row is chosen on its own", func(t *testing.T) {
		tt, state := open(t)
		tt.Key(0, ui.KeyEnter) // the selection rests on the first row, the file
		tt.Frame()
		tt.Frame()
		if want := "@notes "; state.Draft != want {
			t.Fatalf("choosing the files row left the draft %q, want %q", state.Draft, want)
		}

		tt, state = open(t)
		tt.Key(0, ui.KeyDown) // move past the files row to the plugin
		tt.Frame()
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		tt.Frame()
		if want := "@Notes plugin "; state.Draft != want {
			t.Fatalf("choosing the plugin row left the draft %q, want %q", state.Draft, want)
		}
	})
}

func TestReferencePickerNonContiguousGroupHeadings(t *testing.T) {
	refs := []composer.Reference{
		{ID: "context", Source: "workspace", Kind: composer.Page, Label: "Workspace", Group: "reference_group_context"},
		{ID: "skill", Kind: composer.Skill, Label: "Skill", Group: "reference_group_skills"},
		{ID: "context", Source: "teams", Kind: composer.Page, Label: "Teams", Group: "reference_group_context"},
	}
	tt := tray("en", func() *composer.Context {
		return &composer.Context{References: refs, Activity: composer.Activity{Connected: true}}
	})
	if err := tt.Click(i18n.In("en", "composer")); err != nil {
		t.Fatal(err)
	}
	tt.Type("@")
	tt.Frame()
	for _, ref := range refs {
		if _, ok := tt.AccessByRole(ui.RoleOption, ref.Label); !ok {
			t.Fatalf("missing row %q: %q", ref.Label, tt.Texts())
		}
	}
	want := i18n.In("en", "reference_group_context")
	headings := 0
	for _, text := range tt.Texts() {
		if text == want {
			headings++
		}
	}
	if headings != 2 {
		t.Fatalf("want two distinct %q headings, got %d: %q", want, headings, tt.Texts())
	}
}

func TestReferencePickerGroupStableKeyAfterRename(t *testing.T) {
	id := protocol.TeamID{1}
	row := func(name string, revision uint64) composer.Reference {
		t.Helper()
		raw, err := json.Marshal(protocol.TeamReference{ID: id, Revision: revision})
		if err != nil {
			t.Fatal(err)
		}
		return composer.Reference{ID: id.String(), Kind: composer.TeamRecipient, Label: name, Alias: "delivery", Insert: string(raw)}
	}
	team := row("Original name", 7)
	state := composer.New(preview.DemoModel)
	tt := trayOf(state, &owner{}, "en", func() *composer.Context {
		return &composer.Context{
			References: []composer.Reference{{ID: "teams", Kind: composer.Page, Label: "Teams", Children: []composer.Reference{team}}},
			Activity:   composer.Activity{Connected: true},
		}
	})
	if err := tt.Click(i18n.In("en", "composer")); err != nil {
		t.Fatal(err)
	}
	pick := func(name string) {
		t.Helper()
		tt.Type("@delivery")
		tt.Frame()
		if _, ok := tt.AccessByRole(ui.RoleOption, name); !ok {
			t.Fatalf("stable key did not find %q: %q", name, tt.Texts())
		}
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		tt.Frame()
	}
	pick(team.Label)
	original := team
	team = row("New name", 8)
	tt.Frame()
	if len(state.References) != 1 || state.References[0].Insert != original.Insert || state.Draft != "@Original name " {
		t.Fatalf("catalog rename changed the existing selection: draft=%q refs=%+v", state.Draft, state.References)
	}

	pick(team.Label)
	if len(state.References) != 1 || state.References[0].ID != id.String() || state.References[0].Insert != team.Insert ||
		state.Draft != "@Original name @Original name " {
		t.Fatalf("reselection did not retain one updated reference: draft=%q refs=%+v", state.Draft, state.References)
	}
}
