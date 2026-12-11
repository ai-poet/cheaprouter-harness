package live

import (
	"slices"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func (r *Runtime) canDispatchBot(cv *viewmodel.Conversation, comp *composer.State) bool {
	return unsentDraft(cv) && cv.Directory == nil && comp.Project == "" &&
		cv.Node == r.controller.Target().String() && comp.Host == cv.Node &&
		r.resourceVisible(cv.Node)
}

func directBotReferences(roles []protocol.RoleProfile) []composer.Reference {
	if len(roles) == 0 {
		return nil
	}
	bots := make([]composer.Reference, 0, len(roles))
	for _, role := range roles {
		bots = append(bots, composer.Reference{ID: role.ID.String(), Kind: composer.BotRecipient,
			Label: role.Name, Alias: role.Key, Description: role.Description, Icon: icons.Bot})
	}
	return []composer.Reference{{ID: "direct-bots", Kind: composer.Page, Label: "composer_dispatch_bot",
		Key: true, Alias: "bots", Icon: icons.Bot, Group: "reference_group_context", Children: bots}}
}

func directBotTarget(refs []composer.Reference) (protocol.RoleID, bool, error) {
	i := slices.IndexFunc(refs, func(ref composer.Reference) bool { return ref.Kind == composer.BotRecipient })
	if i < 0 {
		return protocol.RoleID{}, false, nil
	}
	id, err := protocol.ParseRoleID(refs[i].ID)
	return id, true, err
}

func creationDirectoryContact(cv *viewmodel.Conversation, command protocol.Command) *viewmodel.DirectoryContact {
	if cv.Directory != nil {
		return cv.Directory
	}
	if input, ok := detail[protocol.CommandCreateSessionPayload](command.Data); command.Kind == "create_session" && ok &&
		input.Association != nil && input.Association.RequestedDirectory == protocol.DirectoryBot {
		return &viewmodel.DirectoryContact{Node: cv.Node, Kind: protocol.DirectoryBot, ID: input.Association.ID}
	}
	return nil
}

type directorySessionKey struct{ node, id string }

func directoryContact(node string, a *protocol.ConversationAssociation) *viewmodel.DirectoryContact {
	if !a.IsDirectoryDiscussion() || a.Namespace != protocol.DirectoryNamespace || a.Kind != a.Directory {
		return nil
	}
	switch a.Kind {
	case protocol.DirectoryBot:
		if a.Bot == nil || a.Team != nil || a.Bot.String() != a.ID {
			return nil
		}
	case protocol.DirectoryTeam:
		if a.Bot != nil {
			return nil
		}
		if a.ID == protocol.DefaultTeamContactID {
			if a.Team != nil {
				return nil
			}
		} else if a.Team == nil || a.Team.String() != a.ID {
			return nil
		}
	default:
		return nil
	}
	return &viewmodel.DirectoryContact{Node: node, Kind: a.Kind, ID: a.ID}
}

func (r *Runtime) rememberDirectory(data *viewmodel.Data) {
	// Keep only contact identity, not any conversation content that may have
	// become inaccessible. A stale link or notice can still reopen its draft.
	remember := func(cv *viewmodel.Conversation) {
		if cv.Directory == nil || unsentDraft(cv) {
			return
		}
		if r.directorySessions == nil {
			r.directorySessions = map[directorySessionKey]viewmodel.DirectoryContact{}
		}
		r.directorySessions[directorySessionKey{cv.Node, cv.ID}] = *cv.Directory
	}
	for _, cv := range data.Unassigned {
		remember(cv)
	}
	for _, p := range data.Projects {
		for _, cv := range p.Conversations {
			remember(cv)
		}
	}
}

func (r *Runtime) openDraftForSession(node, id string) {
	root := r.localRuntime()
	if node == "" {
		node = root.controller.Target().String()
	}
	if cv := root.App.Data.Find(id); cv != nil && cv.Node == node && cv.Directory != nil {
		root.openDirectoryDraft(*cv.Directory, false)
	} else if contact, known := root.directorySessions[directorySessionKey{node, id}]; known {
		root.openDirectoryDraft(contact, false)
	} else {
		root.openDraftOn(node)
	}
}

func (r *Runtime) openDirectory(contact viewmodel.DirectoryContact, fresh bool) {
	root := r.localRuntime()
	owner := root.runtimeFor(contact.Node)
	if !fresh && owner != nil && owner.controller.Connected() {
		var recent *viewmodel.Conversation
		// Directory discussions are standalone: project chats and legacy
		// Bot associations never compete for a standing entry.
		for _, cv := range root.App.Data.Unassigned {
			if cv.Node == contact.Node && cv.Directory.Matches(&contact) && !unsentDraft(cv) && !cv.Archived && !cv.Offline &&
				(recent == nil || cv.Created > recent.Created) {
				recent = cv
			}
		}
		if recent != nil {
			root.pendingSession = ""
			root.App.OpenConversationOn(contact.Node, recent.ID)
			return
		}
	}
	root.openDirectoryDraft(contact, fresh)
}

func (r *Runtime) openDirectoryDraft(contact viewmodel.DirectoryContact, fresh bool) {
	r.pendingSession = ""
	cv := r.draftIn(nil, contact.Node, &contact, fresh)
	r.showDraft(cv, nil).Focus()
}

// A reuse receipt can race a session appearing in another view. Never replace
// that conversation's unsent input with the contact draft being created.
func (r *Runtime) reusedDirectoryHasInput(session protocol.Session, node string) bool {
	existing := r.App.Data.Find(session.ID.String())
	return existing != nil && existing.Node == node && draftHasInput(r.App.Composer(existing.ID))
}

func (r *Runtime) draftCreationCommand(cv *viewmodel.Conversation, comp *composer.State, m composer.Message) (protocol.Command, error) {
	if bot, addressed, err := directBotTarget(m.References); addressed {
		if err != nil || !r.canDispatchBot(cv, comp) {
			return protocol.Command{}, fileActionFault(protocol.ErrorCodeInvalidRequest, "Bot dispatch requires a standalone draft on the Bot's Node")
		}
		// The ordinary draft's model is unrelated to the recipient. The Node
		// resolves the Bot's current model, or returns its standing discussion.
		return protocol.Command{Kind: "create_session", Data: protocol.CommandCreateSessionPayload{
			Association: protocol.NewBotDiscussion(bot), ReuseExisting: true,
		}}, nil
	}
	if contact := cv.Directory; contact != nil {
		if contact.Node != r.controller.Target().String() || comp.Host != contact.Node ||
			comp.Project != "" || !r.resourceVisible(contact.Node) {
			return protocol.Command{}, fileActionFault(protocol.ErrorCodeUnavailable, "directory draft is unavailable on its Node")
		}
		var association *protocol.ConversationAssociation
		switch contact.Kind {
		case protocol.DirectoryBot:
			if id, err := protocol.ParseRoleID(contact.ID); err == nil {
				association = protocol.NewBotDiscussion(id)
			}
		case protocol.DirectoryTeam:
			if contact.ID == protocol.DefaultTeamContactID {
				association = protocol.NewDefaultTeamDiscussion()
			} else if id, err := protocol.ParseTeamID(contact.ID); err == nil {
				association = protocol.NewTeamDiscussion(id)
			}
		}
		if association == nil {
			return protocol.Command{}, fileActionFault(protocol.ErrorCodeInvalidRequest, "unknown directory contact")
		}
		input := protocol.CommandCreateSessionPayload{Association: association, ReuseExisting: !cv.FreshDirectory}
		// An empty choice asks the owning Node to resolve the contact model.
		if m.Model != "" {
			config, revision, err := r.composerConfig(cv.ID, comp, m)
			if err != nil {
				return protocol.Command{}, err
			}
			command := r.creationCommand(nil, nil, config, revision)
			if forwarded, ok := command.Data.(protocol.CommandCreateSessionAtPayload); ok {
				forwarded.Association, forwarded.ReuseExisting = input.Association, input.ReuseExisting
				command.Data = forwarded
				return command, nil
			}
			input.Config = &config
		}
		return protocol.Command{Kind: "create_session", Data: input}, nil
	}

	config, revision, err := r.composerConfig(cv.ID, comp, m)
	if err != nil {
		return protocol.Command{}, err
	}
	var project *protocol.ProjectID
	if config.Resource == nil && comp.Project != "" {
		id, err := protocol.ParseProjectID(comp.Project)
		if err != nil {
			return protocol.Command{}, err
		}
		project = &id
	}
	return r.creationCommand(project, r.draftWorktree(comp, project), config, revision), nil
}
