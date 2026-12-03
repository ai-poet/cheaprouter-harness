package settings

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type BotMemoryActions struct {
	Read func(role string, done func(protocol.BotMemory, bool))
	Save func(role string, expected uint64, text string, done BotMemoryComplete)
	Undo func(role string, expected uint64, done BotMemoryComplete)
}

// BotMemoryInspect checks a retained mutation's original receipt without
// submitting a new mutation.
type BotMemoryInspect func(BotMemoryComplete)
type BotMemoryComplete func(kit.Outcome, protocol.BotMemoryRevision, BotMemoryInspect)

const (
	botDetailsTab = iota
	botMemoryTab
	botNotebookTab
)

// Both sections show the same saved note. The draft keeps the revision it
// was based on until the user reviews a different saved revision.
type botNotebook struct {
	role    string
	actions *BotMemoryActions
	tab     int

	saved            protocol.BotMemory
	base, minimum    uint64
	draft            string
	requested, ready bool
	stale, reading   bool
	writing, confirm bool
	inspect          func()
}

func (n *botNotebook) current(m *Model) bool {
	return m.roleEdit.open && m.roleEdit.memory == n
}

func (n *botNotebook) dirty() bool  { return n.draft != n.saved.Text }
func (n *botNotebook) locked() bool { return n.writing || n.inspect != nil }
func (n *botNotebook) editable() bool {
	return n.ready && !n.locked()
}
func (n *botNotebook) writable() bool {
	return n.editable() && !n.reading && !n.stale && n.base == n.saved.Revision
}

func (n *botNotebook) read(m *Model) {
	if n.reading || n.locked() || n.actions.Read == nil {
		return
	}
	n.requested, n.reading = true, true
	n.actions.Read(n.role, func(value protocol.BotMemory, ok bool) {
		if !n.current(m) {
			return
		}
		n.reading = false
		if !ok || value.Role.String() != n.role || value.Revision < max(n.minimum, n.saved.Revision) {
			n.stale = true
			return
		}
		if !n.dirty() {
			n.draft = value.Text
		}
		if n.draft == value.Text {
			n.base = value.Revision
		}
		n.saved, n.ready, n.stale = value, true, false
	})
}

func (n *botNotebook) mutate(m *Model, undo bool) {
	if !n.writable() || undo && (n.dirty() || !n.saved.CanUndo || n.actions.Undo == nil) ||
		!undo && (!n.dirty() || n.actions.Save == nil) {
		return
	}
	n.writing = true
	done := n.completion(m, undo, n.draft)
	if undo {
		n.actions.Undo(n.role, n.base, done)
	} else {
		n.actions.Save(n.role, n.base, n.draft, done)
	}
}

func (n *botNotebook) completion(m *Model, undo bool, text string) BotMemoryComplete {
	var finished BotMemoryComplete
	finished = func(outcome kit.Outcome, value protocol.BotMemoryRevision, inspect BotMemoryInspect) {
		if !n.current(m) {
			return
		}
		n.writing = false
		n.inspect = nil
		switch outcome {
		case kit.Done:
			if value.Role.String() != n.role || value.Revision <= n.saved.Revision {
				n.stale = true
				return
			}
			if !undo {
				n.saved = protocol.BotMemory{Role: value.Role, Revision: value.Revision, Text: text, CanUndo: value.CanUndo}
				n.base, n.draft = value.Revision, text
			}
			// The receipt has no text. The next read may already be newer
			// than the mutation; use that whole snapshot, not a mix of both.
			n.minimum, n.stale = value.Revision, true
			n.read(m)
		case kit.Conflict, kit.Uncertain:
			n.stale = true
			if inspect != nil {
				n.inspect = func() { inspect(finished) }
			}
		}
	}
	return finished
}

func botMemory(c *ui.Context, m *Model, n *botNotebook) {
	t := func(key string, args ...any) string { return i18n.T(c, key, args...) }
	if !n.requested {
		n.read(m)
	}
	if !n.ready && n.reading {
		kit.Skeleton(c, kit.SkeletonProps{Height: 48})
		return
	}
	if n.inspect != nil {
		kit.PrimaryBusy(c.Key("inspect"), t("bot_note_check"), false, n.writing).OnClick(func() {
			if n.writing {
				return
			}
			n.writing = true
			n.inspect()
		})
	}
	if n.stale && !n.reading && n.inspect == nil {
		ui.Text(c, t("bot_note_refresh_needed")).FontSize(14).TextColor(theme.Of(c).MutedForeground)
	}
	if n.ready && n.tab == botNotebookTab {
		p := theme.Of(c)
		ui.Column(c.Key("draft")).Border(1, p.Border).Radius(p.Radius).Clip().Children(func() {
			kit.CodePane(c.Key(n), n.draft, 180, kit.CodeOptions{Numbers: true, Wrap: true, Editable: n.editable(),
				Changed: func(text string) { n.draft = text }}).Label(t("bot_notebook"))
		})
	}
	if n.ready && !n.stale {
		ui.Text(c, t("bot_note_revision", "revision", n.saved.Revision)).FontSize(14).TextColor(theme.Of(c).MutedForeground)
		if n.tab == botMemoryTab && n.saved.Text == "" {
			ui.Text(c, t("bot_note_empty")).FontSize(14)
		}
	}
	if n.ready && n.tab == botNotebookTab && !n.stale && n.base != n.saved.Revision {
		kit.Field(c, "latest", t("bot_note_saved_text"), "", func() {
			kit.CodePane(c.Key("code"), n.saved.Text, 100, kit.CodeOptions{Numbers: true, Wrap: true, KeepTrailingBreaks: true}).
				Label(t("bot_note_saved_text"))
		})
		kit.Secondary(c.Key("rebase"), t("bot_note_keep_draft", "revision", n.saved.Revision)).Disabled(n.reading).
			OnClick(func() { n.base = n.saved.Revision })
	}
	ui.Row(c.Key("actions")).Gap(8).Wrap().Children(func() {
		kit.Secondary(c.Key("refresh"), t("bot_note_refresh")).Disabled(n.reading || n.locked()).OnClick(func() { n.read(m) })
		if n.tab == botNotebookTab && n.ready {
			kit.Secondary(c.Key("restore"), t("bot_note_restore")).
				Disabled(!n.writable() || n.dirty() || !n.saved.CanUndo || n.actions.Undo == nil).
				OnClick(func() { n.confirm = true })
			kit.PrimaryBusy(c.Key("save"), t("settings_save"), !n.writable() || !n.dirty() || n.actions.Save == nil, n.writing).
				OnClick(func() { n.mutate(m, false) })
		}
	})
	if confirm(c, "restore-note", &n.confirm, t("bot_note_restore"), t("bot_note_restore_prompt", "name", m.roleEdit.role.Name), t("bot_note_restore")) {
		n.mutate(m, true)
	}
}
