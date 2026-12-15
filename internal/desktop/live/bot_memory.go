package live

import (
	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func (r *Runtime) botMemoryActions() *settings.BotMemoryActions {
	// This is the direct controller of the local Node, not a package scope
	// or the execution Node of the selected device or project.
	ownerFor := func(raw string) (*Runtime, protocol.RoleID) {
		id, err := protocol.ParseRoleID(raw)
		owner := r.settingsOwner()
		if err != nil || owner == nil || !owner.showsSettings() {
			return nil, id
		}
		return owner, id
	}
	return &settings.BotMemoryActions{
		Read: func(raw string, done func(protocol.BotMemory, bool)) {
			if owner, role := ownerFor(raw); owner != nil {
				owner.readBotMemory(role, done)
			} else {
				done(protocol.BotMemory{}, false)
			}
		},
		Save: func(raw string, revision uint64, text string, done settings.BotMemoryComplete) {
			if owner, role := ownerFor(raw); owner != nil {
				owner.mutateBotMemory(role, revision, protocol.Command{Kind: "save_bot_memory",
					Data: protocol.SaveBotMemory{Role: role, ExpectedRevision: &revision, Text: &text}}, "bot_note_saved", done)
			} else {
				done(kit.Failed, protocol.BotMemoryRevision{}, nil)
			}
		},
		Undo: func(raw string, revision uint64, done settings.BotMemoryComplete) {
			if owner, role := ownerFor(raw); owner != nil {
				owner.mutateBotMemory(role, revision, protocol.Command{Kind: "undo_bot_memory",
					Data: protocol.UndoBotMemory{Role: role, ExpectedRevision: &revision}}, "bot_note_restored", done)
			} else {
				done(kit.Failed, protocol.BotMemoryRevision{}, nil)
			}
		},
	}
}

func (r *Runtime) readBotMemory(role protocol.RoleID, done func(protocol.BotMemory, bool)) {
	current := r.settingsCurrent()
	if !r.async(func() {
		out, err := r.controller.Do(r.ctx, protocol.Command{Kind: "read_bot_memory", Data: protocol.ReadBotMemory{Role: role}})
		value, ok := detail[protocol.BotMemory](out.Data)
		ok = err == nil && out.Kind == "bot_memory" && ok && value.Role == role
		r.enqueue(func(c *ui.Context) {
			if !current() {
				return
			}
			if !ok {
				r.rememberDiagnostic(err)
				kit.Toast(c, kit.Failed, i18n.T(c, "bot_note_read_failed"))
			}
			done(value, ok)
		})
	}) {
		done(protocol.BotMemory{}, false)
	}
}

func (r *Runtime) mutateBotMemory(role protocol.RoleID, expected uint64, command protocol.Command, success string, done settings.BotMemoryComplete) {
	current := r.settingsCurrent()
	request := r.controller.Prepare(command)
	report := func(c *ui.Context, out protocol.Output, err error, inspect settings.BotMemoryInspect, done settings.BotMemoryComplete) {
		if !current() {
			return
		}
		r.rememberDiagnostic(err)
		value, ok := detail[protocol.BotMemoryRevision](out.Data)
		outcome, key := kit.Failed, "bot_note_write_failed"
		code := faultCode(err)
		switch {
		case inspect != nil || code == protocol.ErrorCodeOutcomeUnknown:
			outcome, key = kit.Uncertain, "bot_note_unknown"
		case code == protocol.ErrorCodeConflict || code == protocol.ErrorCodeRevisionConflict:
			outcome, key = kit.Conflict, "bot_note_conflict"
		case err == nil && out.Kind == "bot_memory_revision" && ok && value.Role == role && value.Revision > expected:
			outcome, key = kit.Done, success
		case err == nil:
			// An invalid success reply is not proof that nothing changed.
			outcome, key = kit.Uncertain, "bot_note_unknown"
		}
		kit.Toast(c, outcome, i18n.T(c, key))
		done(outcome, value, inspect)
	}
	var inspect settings.BotMemoryInspect
	inspect = func(done settings.BotMemoryComplete) {
		if !current() {
			return
		}
		if !r.async(func() {
			resolution, err := r.controller.Resolve(r.ctx, request)
			var out protocol.Output
			var next settings.BotMemoryInspect
			if err != nil {
				next = inspect
			} else if out, err = resolution.Result(); client.Retained(err) {
				next = inspect
			}
			r.enqueue(func(c *ui.Context) { report(c, out, err, next, done) })
		}) {
			done(kit.Uncertain, protocol.BotMemoryRevision{}, inspect)
		}
	}
	if !r.async(func() {
		out, err := r.controller.Settle(r.ctx, request)
		var next settings.BotMemoryInspect
		if client.Retained(err) {
			next = inspect
		}
		r.enqueue(func(c *ui.Context) { report(c, out, err, next, done) })
	}) {
		done(kit.Failed, protocol.BotMemoryRevision{}, nil)
	}
}
