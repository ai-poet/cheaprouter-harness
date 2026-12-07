package settings

import (
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type notebookMutation struct {
	role     string
	expected uint64
	text     string
	done     BotMemoryComplete
}

type notebookRead struct {
	role string
	done func(protocol.BotMemory, bool)
}

type botNotebookFixture struct {
	*Model
	*ui.Tester
	first, second protocol.RoleID
	reads         []notebookRead
	saves, undos  []notebookMutation
	confirm       func(int)
}

func newBotNotebookFixture() *botNotebookFixture {
	f := &botNotebookFixture{first: protocol.NewRoleID(), second: protocol.NewRoleID()}
	f.Model = &Model{Live: true, Roles: []viewmodel.Role{{ID: f.first.String(), Key: "helper", Name: "Helper"}, {ID: f.second.String(), Key: "reviewer", Name: "Reviewer"}}}
	f.BotMemoryActions = &BotMemoryActions{
		Read: func(role string, done func(protocol.BotMemory, bool)) {
			f.reads = append(f.reads, notebookRead{role, done})
		},
		Save: func(role string, expected uint64, text string, done BotMemoryComplete) {
			f.saves = append(f.saves, notebookMutation{role, expected, text, done})
		},
		Undo: func(role string, expected uint64, done BotMemoryComplete) {
			f.undos = append(f.undos, notebookMutation{role, expected, "", done})
		},
	}
	f.Tester = ui.NewTesterWith(func(c *ui.Context) {
		kit.BindConfirmations(c, func(_ kit.Confirmation, respond func(int)) { f.confirm = respond })
		bots(c, f.Model)
	}, 680, 840, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	f.Tester.SetLocale("en")
	f.EditBot(f.first.String())
	f.settle()
	return f
}

func (f *botNotebookFixture) settle() {
	f.Frame()
	f.Advance(time.Second)
	f.Frame()
}

func (f *botNotebookFixture) selectTab(t *testing.T, key string) {
	t.Helper()
	tab, ok := f.AccessByRole(ui.RoleRadio, i18n.In("en", key))
	if !ok {
		t.Fatalf("missing %s tab: %q", key, f.Texts())
	}
	f.ClickAt(tab.Bounds.X+tab.Bounds.W/2, tab.Bounds.Y+tab.Bounds.H/2)
	f.settle()
}

func (f *botNotebookFixture) typeDraft(t *testing.T, text string) {
	t.Helper()
	editor, ok := f.AccessByRole(ui.RoleTextField, i18n.In("en", "bot_notebook"))
	if !ok {
		t.Fatalf("missing notebook editor: %q", f.Texts())
	}
	f.ClickAt(editor.Bounds.X+editor.Bounds.W/2, editor.Bounds.Y+editor.Bounds.H/2)
	f.Type(text)
	f.Frame()
}

func TestBotNotebookEditAndRestore(t *testing.T) {
	en := func(key string, args ...any) string { return i18n.In("en", key, args...) }
	f := newBotNotebookFixture()
	f.selectTab(t, "bot_memory")
	if len(f.reads) != 1 || f.reads[0].role != f.first.String() {
		t.Fatalf("initial read did not target the open Bot: %v", f.reads)
	}
	f.reads[0].done(protocol.BotMemory{Role: f.first}, true)
	f.Frame()
	if !f.HasText(en("bot_note_revision", "revision", 0)) || !f.HasText(en("bot_note_empty")) {
		t.Fatalf("empty memory overview: %q", f.Texts())
	}
	f.selectTab(t, "bot_notebook")
	const draft = "First line\nLast line\n"
	f.typeDraft(t, draft)
	if len(f.reads) != 1 || len(f.saves) != 0 || f.roleEdit.memory.draft != draft {
		t.Fatalf("editing did not stay local, editor = %q", f.roleEdit.memory.draft)
	}
	clickButton(t, f.Tester, en("settings_save"))
	if len(f.saves) != 1 || f.saves[0].expected != 0 || f.saves[0].role != f.first.String() || f.saves[0].text != draft {
		t.Fatal("save did not send the exact plain text against revision zero")
	}
	f.saves[0].done(kit.Done, protocol.BotMemoryRevision{Role: f.first, Revision: 1, CanUndo: true}, nil)
	if len(f.reads) != 2 {
		t.Fatal("no read after save")
	}
	f.reads[1].done(protocol.BotMemory{Role: f.first, Revision: 1, Text: draft, CanUndo: true}, true)
	f.settle()
	clickButton(t, f.Tester, en("bot_note_restore"))
	f.Frame()
	if f.confirm == nil || len(f.undos) != 0 {
		t.Fatal("restore ran before confirmation")
	}
	f.confirm(1)
	f.settle()
	if len(f.undos) != 1 || f.undos[0].expected != 1 || f.undos[0].role != f.first.String() {
		t.Fatal("restore did not use the loaded revision")
	}
	f.undos[0].done(kit.Done, protocol.BotMemoryRevision{Role: f.first, Revision: 2}, nil)
	if len(f.reads) != 3 || f.roleEdit.memory.draft != draft {
		t.Fatal("restore must read text rather than infer it from the receipt")
	}
	f.reads[2].done(protocol.BotMemory{Role: f.first, Revision: 2}, true)
	f.settle()
	if f.roleEdit.memory.draft != "" || !findButton(t, f.Tester, en("bot_note_restore")).Disabled {
		t.Fatal("restore did not load the previous text or left a second restore enabled")
	}
	f.selectTab(t, "bot_memory")
	if len(f.reads) != 3 || !f.HasText(en("bot_note_revision", "revision", 2)) || !f.HasText(en("bot_note_empty")) {
		t.Fatalf("memory did not share the restored revision: %q", f.Texts())
	}
}

func TestBotNotebookConflictPreservesDraft(t *testing.T) {
	en := func(key string, args ...any) string { return i18n.In("en", key, args...) }
	f := newBotNotebookFixture()
	f.selectTab(t, "bot_notebook")
	f.reads[0].done(protocol.BotMemory{Role: f.first, Revision: 5}, true)
	f.Frame()
	f.typeDraft(t, "my draft")
	clickButton(t, f.Tester, en("settings_save"))
	if len(f.saves) != 1 {
		t.Fatal("edited notebook did not allow saving")
	}
	f.saves[0].done(kit.Conflict, protocol.BotMemoryRevision{}, nil)
	f.settle()
	if !findButton(t, f.Tester, en("settings_save")).Disabled {
		t.Fatal("conflict allowed a blind retry")
	}
	clickButton(t, f.Tester, en("bot_note_refresh"))
	f.reads[1].done(protocol.BotMemory{Role: f.first, Revision: 6, Text: "another edit", CanUndo: true}, true)
	f.settle()
	n := f.roleEdit.memory
	if n.draft != "my draft" || n.base != 5 || !f.HasText(en("bot_note_saved_text")) ||
		!findButton(t, f.Tester, en("settings_save")).Disabled {
		t.Fatal("refresh discarded the draft, silently rebased it, or hid the saved text")
	}
	clickButton(t, f.Tester, en("bot_note_keep_draft", "revision", 6))
	if len(f.saves) != 1 {
		t.Fatal("reviewing the current revision submitted a save")
	}
	clickButton(t, f.Tester, en("settings_save"))
	if len(f.saves) != 2 || f.saves[1].expected != 6 || f.saves[1].text != "my draft" {
		t.Fatal("explicit save did not keep the draft at the reviewed revision")
	}
}

func TestBotNotebookUncertainChecksReceipt(t *testing.T) {
	en := func(key string) string { return i18n.In("en", key) }
	f := newBotNotebookFixture()
	f.selectTab(t, "bot_notebook")
	f.reads[0].done(protocol.BotMemory{Role: f.first}, true)
	f.Frame()
	f.typeDraft(t, "draft")
	clickButton(t, f.Tester, en("settings_save"))
	if len(f.saves) != 1 {
		t.Fatal("edited notebook did not allow saving")
	}
	var inspected BotMemoryComplete
	f.saves[0].done(kit.Uncertain, protocol.BotMemoryRevision{}, func(done BotMemoryComplete) { inspected = done })
	f.settle()
	if !findButton(t, f.Tester, en("settings_save")).Disabled || !findButton(t, f.Tester, en("bot_note_refresh")).Disabled {
		t.Fatal("unresolved mutation allowed a new save or refresh")
	}
	clickButton(t, f.Tester, en("bot_note_check"))
	if inspected == nil || len(f.saves) != 1 || len(f.reads) != 1 {
		t.Fatal("check must inspect the original request, not save or infer from a read")
	}
	inspected(kit.Done, protocol.BotMemoryRevision{Role: f.first, Revision: 1, CanUndo: true}, nil)
	f.reads[1].done(protocol.BotMemory{Role: f.first, Revision: 2, Text: "a later write"}, true)
	f.settle()
	n := f.roleEdit.memory
	if n.draft != "a later write" || n.base != 2 || n.saved.CanUndo {
		t.Fatal("the later snapshot was mixed with the older receipt")
	}
}

func TestBotMemoryIgnoresStaleContext(t *testing.T) {
	f := newBotNotebookFixture()
	f.selectTab(t, "bot_memory")
	oldRead := f.reads[0].done
	f.CloseNodeDialogs()
	f.EditBot(f.second.String())
	f.settle()
	f.selectTab(t, "bot_notebook")
	oldRead(protocol.BotMemory{Role: f.first, Revision: 8, Text: "old Bot"}, true)
	if f.roleEdit.memory.ready || f.roleEdit.memory.draft != "" {
		t.Fatal("closed Bot's read reached the new detail")
	}
	f.reads[1].done(protocol.BotMemory{Role: f.second, Revision: 4, Text: "current Bot"}, true)
	if f.roleEdit.memory.draft != "current Bot" {
		t.Fatal("current Bot's read was ignored")
	}
	f.Frame()
	f.typeDraft(t, "!")
	clickButton(t, f.Tester, i18n.In("en", "settings_save"))
	if len(f.saves) != 1 {
		t.Fatal("edited notebook did not allow saving")
	}
	oldSave := f.saves[0].done
	f.CloseNodeDialogs()
	f.EditBot(f.second.String())
	f.settle()
	f.selectTab(t, "bot_notebook")
	oldSave(kit.Done, protocol.BotMemoryRevision{Role: f.second, Revision: 5, CanUndo: true}, nil)
	if len(f.reads) != 3 || f.roleEdit.memory.ready || f.roleEdit.memory.draft != "" {
		t.Fatal("stale save affected the replacement editor for the same Bot")
	}
}
