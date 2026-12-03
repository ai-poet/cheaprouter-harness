package live

import (
	"encoding/json"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type attachmentSessionWaiter func(*ui.Context, protocol.Session, error)

// ensureAttachmentSession coalesces the first draft upload without sending input.
func (x *conversationActions) ensureAttachmentSession(done func(*ui.Context, protocol.Session, error)) {
	if session, ok := x.r.session(x.cv.ID); ok {
		done(x.c, session, nil)
		return
	}
	r := x.r
	before := x.cv.ID
	if r.attachmentSessionWaiters == nil {
		r.attachmentSessionWaiters = map[string][]attachmentSessionWaiter{}
	}
	if waiters, ok := r.attachmentSessionWaiters[before]; ok {
		r.attachmentSessionWaiters[before] = append(waiters, done)
		return
	}
	if r.draftSubmitted(x.cv) {
		done(x.c, protocol.Session{}, fileActionFault(protocol.ErrorCodeOutcomeUnknown, "session creation is awaiting its receipt"))
		return
	}
	if start := r.pendingSessionBase(x.comp); start != nil {
		x.startSessionBase(start, func(c *ui.Context, err error) {
			if err != nil {
				done(c, protocol.Session{}, err)
				return
			}
			next := *x
			next.c = c
			next.ensureAttachmentSession(done)
		})
		return
	}
	message := composer.Message{Model: x.comp.Model, Mode: x.comp.Mode, Permission: x.comp.Permission, Features: x.comp.Features}
	if bot := x.comp.DirectBot(); bot != "" && x.cv.Directory == nil {
		message.References = []composer.Reference{{Kind: composer.BotRecipient, ID: bot}}
	}
	if chosen := x.comp.Chosen(r.models()); chosen.Reasoning {
		message.Effort = x.comp.EffortName(x.c, chosen)
	}
	command, err := r.draftCreationCommand(x.cv, x.comp, message)
	if err != nil {
		done(x.c, protocol.Session{}, err)
		return
	}
	contact := creationDirectoryContact(x.cv, command)
	r.attachmentSessionWaiters[before] = []attachmentSessionWaiter{done}
	r.conversationCreating[before] = true
	r.executeCreation("create/"+before, command, func(c *ui.Context, out protocol.Output, err error) {
		delete(r.conversationCreating, before)
		waiters := r.attachmentSessionWaiters[before]
		delete(r.attachmentSessionWaiters, before)
		var session protocol.Session
		if err == nil {
			var ok bool
			session, ok = detail[protocol.Session](out.Data)
			if !ok {
				err = fileActionFault(protocol.ErrorCodeOutcomeUnknown, "session creation result is unavailable")
			} else if contact != nil && !contact.Matches(directoryContact(x.cv.Node, session.Association)) {
				err = fileActionFault(protocol.ErrorCodeOutcomeUnknown, "session creation result does not match the directory contact")
			} else if contact != nil && r.reusedDirectoryHasInput(session, x.cv.Node) {
				err = fileActionFault(protocol.ErrorCodeConflict, "the directory session already has unsent input")
			}
		}
		if err == nil {
			x.cv.Directory = contact
			r.admittedSessions[session.ID.String()] = session
			r.App.ReplaceConversationID(before, session.ID.String())
			r.browserAdopt(before, session.ID.String())
			x.cv.ID = session.ID.String()
			r.composerInitialized[x.cv.ID] = true
			r.composerRevisions[x.cv.ID] = session.Revision
			r.composerBases[x.comp] = session.Config
			r.adoptCreatedConfig(x.comp, session)
			key, _ := json.Marshal(session.Config)
			r.composerObserved[x.cv.ID] = string(key)
			r.project()
			if x.created != nil {
				x.created(session)
			}
		}
		for _, waiter := range waiters {
			waiter(c, session, err)
		}
	})
}
