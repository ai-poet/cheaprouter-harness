package live

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preferences"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type teamComposer struct {
	composer    *composer.State
	singleModel *preferences.Model
	members     map[string]*composer.MemberModel
	revision    uint64
	observed    string
	autoAttempt string
	saving      bool
	selecting   bool
	selection   *protocol.TeamSelection
	baseConfig  protocol.SessionConfig
	pending     *protocol.Command
	waiters     []func(bool)
}

const defaultTeamID = "default"

func cloneModelPreference(model *preferences.Model) *preferences.Model {
	if model == nil {
		return nil
	}
	copy := *model
	copy.Features = maps.Clone(model.Features)
	return &copy
}

func captureSingleModel(comp *composer.State, models []composer.Model) *preferences.Model {
	if comp.Model == "" {
		return nil
	}
	provider, model, _ := strings.Cut(comp.Model, "/")
	providerID, _ := protocol.ParseProviderID(provider)
	choice := &preferences.Model{Provider: providerID, Model: model, Features: maps.Clone(comp.Features)}
	if selected := comp.Chosen(models); selected.ID == comp.Model && selected.Reasoning {
		choice.Effort = parseEffort(comp.EffortName(nil, selected))
	}
	return choice
}

func applySingleModel(comp *composer.State, choice *preferences.Model, models []composer.Model) {
	comp.Model = modelKey(choice.Provider, choice.Model)
	comp.Effort = 0
	comp.Features = maps.Clone(choice.Features)
	if comp.Features == nil {
		comp.Features = map[string]string{}
	}
	for _, model := range models {
		if model.ID != comp.Model || !model.Reasoning {
			continue
		}
		if index := slices.Index(model.Efforts, effortName(choice.Effort)); index >= 0 {
			comp.Effort = float64(index)
		} else if index := slices.Index(model.Efforts, model.DefaultEffort); index >= 0 {
			comp.Effort = float64(index)
		}
		break
	}
}

func (r *Runtime) savedSingleModel(node protocol.NodeID, saved *preferences.Composer) *preferences.Model {
	if saved == nil {
		return nil
	}
	choice := saved.SingleModel
	if choice == nil && saved.Team == "" {
		choice = saved.Model
	}
	if choice == nil || choice.Source != node && !(r.parent != nil && r.forwards(choice.Provider) && choice.Source == r.parent.controller.Target()) {
		return nil
	}
	return cloneModelPreference(choice)
}

func (r *Runtime) rememberSingleModel(state *teamComposer, comp *composer.State, models []composer.Model) {
	choice := captureSingleModel(comp, models)
	state.singleModel = cloneModelPreference(choice)
	if choice == nil {
		return
	}
	local := r.localRuntime()
	if local.Preferences == nil {
		return
	}
	saved := local.Preferences.Data.Composer
	if saved == nil {
		saved = &preferences.Composer{}
		local.Preferences.Data.Composer = saved
	}
	choice.Source = r.controller.Target()
	if r.parent != nil && r.forwards(choice.Provider) {
		choice.Source = r.parent.controller.Target()
	}
	saved.SingleModel = cloneModelPreference(choice)
}

func selectedTeam(roles protocol.RoleSnapshot) string {
	if roles.Execution == protocol.ConversationExecutionModel {
		return ""
	}
	if roles.Team != nil {
		return roles.Team.ID.String()
	}
	return defaultTeamID
}

func memberChoice(comp *composer.State, role protocol.RoleProfile, roles protocol.RoleSnapshot, models []composer.Model) *composer.MemberModel {
	model := role.Model
	if override, ok := roles.Models[role.ID]; ok {
		model = &override
	}
	id, effort := roleModelView(model)
	if id == "" {
		return &composer.MemberModel{Model: comp.Model, Effort: comp.Effort, Features: maps.Clone(comp.Features), InheritFeatures: true}
	}
	_, overridden := roles.Models[role.ID]
	choice := &composer.MemberModel{Model: id, Features: maps.Clone(comp.Features), Overridden: overridden, InheritFeatures: model.Features == nil}
	if model.Features != nil {
		choice.Features = maps.Clone(*model.Features)
	}
	for _, candidate := range models {
		if candidate.ID == id {
			if effort == "" {
				effort = candidate.DefaultEffort
			}
			choice.Effort = float64(max(0, slices.Index(candidate.Efforts, effort)))
			choice.Features = retainedMemberFeatures(choice.Features, candidate)
			break
		}
	}
	return choice
}

func retainedMemberFeatures(selected map[string]string, model composer.Model) map[string]string {
	result := map[string]string{}
	for _, feature := range model.Features {
		value, chosen := selected[feature.ID]
		if chosen && slices.ContainsFunc(feature.Options, func(option composer.FeatureOption) bool { return option.ID == value }) {
			result[feature.ID] = value
		}
	}
	return result
}

func composerTeamKey(comp *composer.State) string {
	encoded, _ := json.Marshal(struct {
		Team   string
		Models map[string]*composer.MemberModel
	}{comp.Team, comp.MemberModels})
	return string(encoded)
}

func teamLeadName(id *protocol.RoleID, profiles []protocol.RoleProfile) string {
	if id == nil {
		return ""
	}
	for _, profile := range profiles {
		if profile.ID == *id {
			return profile.Name
		}
	}
	return ""
}

func teamCatalog(snapshot protocol.Snapshot, roles protocol.RoleSnapshot) []composer.Team {
	all := composer.Team{ID: defaultTeamID, Name: i18n.In("en", "team_default")}
	for _, role := range snapshot.Roles {
		_, overridden := roles.Models[role.ID]
		all.Members = append(all.Members, composerMember(role, overridden))
	}
	result := []composer.Team{all}
	for _, team := range snapshot.Teams {
		view := composer.Team{ID: team.ID.String(), Name: team.Name, Description: team.Description, Lead: teamLeadName(team.Lead, snapshot.Roles), Avatar: teamAvatar(team.Appearance)}
		for _, id := range team.Members {
			for _, role := range snapshot.Roles {
				if role.ID == id {
					_, overridden := roles.Models[id]
					view.Members = append(view.Members, composerMember(role, overridden))
					break
				}
			}
		}
		result = append(result, view)
	}
	if roles.Execution == protocol.ConversationExecutionTeam {
		id := selectedTeam(roles)
		index := slices.IndexFunc(result, func(team composer.Team) bool { return team.ID == id })
		if index < 0 {
			result = append(result, composer.Team{ID: id, Name: id})
			index = len(result) - 1
		}
		result[index].Members = nil
		result[index].Lead = teamLeadName(roles.Lead, roles.Profiles)
		for _, role := range roles.Profiles {
			_, overridden := roles.Models[role.ID]
			result[index].Members = append(result[index].Members, composerMember(role, overridden))
		}
	}
	return result
}

func teamCatalogChanged(id string, snapshot protocol.Snapshot, roles protocol.RoleSnapshot) bool {
	if selectedTeam(roles) != id {
		return true
	}
	if id == "" {
		return false
	}
	profiles := snapshot.Roles
	if id != defaultTeamID {
		index := slices.IndexFunc(snapshot.Teams, func(team protocol.TeamProfile) bool { return team.ID.String() == id })
		if index < 0 {
			return false
		}
		team := snapshot.Teams[index]
		if roles.Team == nil || roles.Team.Revision != team.Revision {
			return true
		}
		profiles = nil
		for _, role := range snapshot.Roles {
			if slices.Contains(team.Members, role.ID) {
				profiles = append(profiles, role)
			}
		}
	}
	if len(profiles) != len(roles.Profiles) {
		return true
	}
	for _, role := range profiles {
		if !slices.ContainsFunc(roles.Profiles, func(captured protocol.RoleProfile) bool {
			return captured.ID == role.ID && captured.Revision == role.Revision
		}) {
			return true
		}
	}
	return false
}

func (r *Runtime) projectTeamComposer(cv *viewmodel.Conversation, comp *composer.State, ctx *composer.Context, language string) {
	if r.teams == nil {
		return
	}
	snapshot := r.snapshot()
	session, exists := r.session(cv.ID)
	ctx.Teams = teamCatalog(snapshot, session.Roles)
	r.teams.locale = language
	ctx.Teams[0].Name = i18n.In(language, "team_default")
	fixed := cv.Directory != nil && cv.Directory.Kind == protocol.DirectoryTeam
	if fixed && !slices.ContainsFunc(ctx.Teams, func(t composer.Team) bool { return t.ID == cv.Directory.ID }) {
		ctx.Teams = append(ctx.Teams, composer.Team{ID: cv.Directory.ID, Name: cv.Directory.Name, Avatar: cv.Directory.Avatar})
	}
	state := r.teams.composers[cv.ID]
	if state == nil {
		state = &teamComposer{composer: comp, members: map[string]*composer.MemberModel{}}
		r.teams.composers[cv.ID] = state
		local := r.localRuntime()
		if local.Preferences != nil {
			state.singleModel = r.savedSingleModel(snapshot.Node, local.Preferences.Data.Composer)
		}
		if exists {
			r.applyTeamComposer(comp, session, ctx.Models)
		} else if !fixed {
			// A new conversation starts in single-model mode by default;
			// team execution is chosen explicitly per conversation.
			comp.Team = ""
			comp.MemberModels = map[string]*composer.MemberModel{}
			for _, role := range snapshot.Roles {
				comp.MemberModels[role.ID.String()] = memberChoice(comp, role, protocol.DefaultRoleSnapshot(), ctx.Models)
			}
		}
		if comp.Team == "" && comp.Model != "" {
			state.singleModel = captureSingleModel(comp, ctx.Models)
		}
		state.revision = session.Revision
		state.observed = composerTeamKey(comp)
	}
	// Do not reseed team or member choices while an explicit execution switch
	// is waiting for the Node's revision.
	if exists && session.Revision != state.revision && !state.saving && !state.selecting {
		if composerTeamKey(comp) == state.observed {
			r.applyTeamComposer(comp, session, ctx.Models)
			state.observed = composerTeamKey(comp)
		}
		state.revision = session.Revision
	}
	if fixed {
		comp.Team = cv.Directory.ID
		for _, team := range ctx.Teams {
			if team.ID == comp.Team {
				lead := session.Roles.Lead
				if !exists {
					for _, entry := range snapshot.Teams {
						if entry.ID.String() == comp.Team {
							lead = entry.EffectiveLead()
							break
						}
					}
				}
				preferred := ""
				if lead != nil {
					preferred = lead.String()
				}
				comp.SelectInitialMember(team, preferred)
				break
			}
		}
	}
	comp.SelectTeam = func(id string) bool {
		if fixed || ctx.Readonly || state.saving || state.pending != nil || r.composerSaving[cv.ID] {
			return false
		}
		changed := id != comp.Team || exists && teamCatalogChanged(id, snapshot, session.Roles)
		if !changed {
			return true
		}
		if comp.Team == "" && id != "" {
			r.rememberSingleModel(state, comp, ctx.Models)
		} else if comp.Team != "" && id == "" {
			if state.singleModel != nil {
				applySingleModel(comp, state.singleModel, ctx.Models)
			} else {
				comp.Model, comp.Effort, comp.Features = "", 0, map[string]string{}
				r.defaultComposer(comp)
			}
		}
		state.selecting, state.selection, state.autoAttempt = exists, nil, ""
		comp.Team, comp.MemberModels = id, nil
		for _, team := range snapshot.Teams {
			if team.ID.String() != id {
				continue
			}
			revision := team.Revision
			if exists {
				state.selection = &protocol.TeamSelection{ID: team.ID, Revision: &revision}
			}
			if !exists && team.Model != nil {
				choice := memberChoice(comp, protocol.RoleProfile{Model: team.Model}, protocol.DefaultRoleSnapshot(), ctx.Models)
				comp.Model, comp.Effort, comp.Features = choice.Model, choice.Effort, choice.Features
			}
			break
		}
		return true
	}
	// A changed execution starts with that catalog's inherited member choices.
	if comp.MemberModels == nil {
		comp.MemberModels = map[string]*composer.MemberModel{}
	}
	if state.members == nil {
		state.members = map[string]*composer.MemberModel{}
	}
	profiles := snapshot.Roles
	roles := protocol.DefaultRoleSnapshot()
	var catalog *protocol.TeamProfile
	if exists && !state.selecting && selectedTeam(session.Roles) == comp.Team {
		profiles, roles = session.Roles.Profiles, session.Roles
	} else if i := slices.IndexFunc(snapshot.Teams, func(team protocol.TeamProfile) bool {
		return team.ID.String() == comp.Team
	}); i >= 0 {
		catalog = &snapshot.Teams[i]
	}
	members := map[string]bool{}
	for _, team := range ctx.Teams {
		if team.ID == comp.Team {
			baseComposer := comp
			if fixed && comp.Model == "" {
				baseComposer = directoryModelBase(comp, snapshot.Defaults.Config, ctx.Models)
			}
			for _, member := range team.Members {
				members[member.ID] = true
				for _, role := range profiles {
					if role.ID.String() != member.ID {
						continue
					}
					if catalog != nil {
						// The Node applies this catalog default when it captures
						// the team, so it is not a per-session override to send.
						if model, ok := catalog.MemberModels[role.ID]; ok {
							role.Model = &model
						} else if role.Model == nil && fixed {
							role.Model = catalog.Model
						}
					}
					base := memberChoice(baseComposer, role, roles, ctx.Models)
					choice := comp.MemberModels[member.ID]
					if choice == nil || !choice.Overridden || reflect.DeepEqual(choice, state.members[member.ID]) {
						comp.MemberModels[member.ID] = base
					}
					copy := *base
					copy.Features = maps.Clone(base.Features)
					state.members[member.ID] = &copy
					break
				}
			}
		}
	}
	for id := range comp.MemberModels {
		if !members[id] {
			delete(comp.MemberModels, id)
			delete(state.members, id)
		}
	}
	comp.TeamLocked = state.saving || state.pending != nil || r.composerSaving[cv.ID]
	key := composerTeamKey(comp)
	if !exists || ctx.Readonly || state.saving || state.pending != nil || r.composerSaving[cv.ID] || !state.selecting && key == state.observed || key == state.autoAttempt {
		return
	}
	state.autoAttempt = key
	r.withComposerTeam(session, comp, func(protocol.Session) {})
}

func (r *Runtime) applyTeamComposer(comp *composer.State, session protocol.Session, models []composer.Model) {
	comp.Team = selectedTeam(session.Roles)
	comp.MemberModels = map[string]*composer.MemberModel{}
	for _, role := range session.Roles.Profiles {
		comp.MemberModels[role.ID.String()] = memberChoice(comp, role, session.Roles, models)
	}
}

func selectedMemberModels(comp *composer.State, models []composer.Model, roles protocol.RoleSnapshot) (map[protocol.RoleID]protocol.RoleModel, error) {
	result := map[protocol.RoleID]protocol.RoleModel{}
	if comp.Team == "" {
		return result, nil
	}
	for _, role := range roles.Profiles {
		choice := comp.MemberModels[role.ID.String()]
		if choice == nil || !choice.Overridden {
			continue
		}
		model, err := composerMemberModel(choice, models)
		if err != nil {
			return nil, err
		}
		if model != nil {
			previous := role.Model
			if override, exists := roles.Models[role.ID]; exists {
				previous = &override
			}
			base := memberChoice(comp, role, roles, models)
			if previous != nil && choice.Model == base.Model && choice.Effort == base.Effort {
				model.Effort = previous.Effort
			}
			if previous != nil && previous.Features != nil && choice.Model == base.Model && maps.Equal(choice.Features, base.Features) {
				model.Features = previous.Features
			}
			result[role.ID] = *model
		}
	}
	return result, nil
}

// withComposerTeam serializes exact team writes before admitting user input.
func (r *Runtime) withComposerTeam(session protocol.Session, comp *composer.State, done func(protocol.Session)) {
	r.withComposerTeamAttempt(session, comp, false, done)
}

func isDirectoryTeamSession(session protocol.Session) bool {
	if session.Project != nil || session.Association == nil || session.Roles.Team == nil {
		return false
	}
	if session.Association.IsDirectoryDiscussion() {
		return session.Association.Directory == protocol.DirectoryTeam && session.Association.ID == session.Roles.Team.ID.String()
	}
	return session.Association.Namespace == protocol.DirectoryNamespace &&
		(session.Association.Kind == protocol.DirectoryTeam || session.Association.Kind == "squad_desk") &&
		session.Association.ID == session.Roles.Team.ID.String()
}

func isDirectoryRoleSession(session protocol.Session) bool {
	if session.Project != nil || session.Association == nil || session.Association.Team != nil {
		return false
	}
	if session.Association.IsDirectoryDiscussion() {
		return session.Association.Directory == protocol.DirectoryBot
	}
	return session.Association.Namespace == protocol.DirectoryNamespace &&
		(session.Association.Kind == protocol.DirectoryBot || session.Association.Kind == "bot_desk") &&
		session.Roles.Team == nil &&
		len(session.Roles.Profiles) == 1 &&
		session.Association.ID == session.Roles.Profiles[0].ID.String()
}

func isDefaultDirectoryTeamSession(session protocol.Session) bool {
	if session.Project != nil || session.Association == nil || session.Association.Team != nil || session.Association.Bot != nil ||
		session.Association.ID != protocol.DefaultTeamContactID || session.Roles.Team != nil {
		return false
	}
	if session.Association.IsDirectoryDiscussion() {
		return session.Association.Directory == protocol.DirectoryTeam
	}
	return session.Association.Namespace == protocol.DirectoryNamespace &&
		(session.Association.Kind == protocol.DirectoryTeam || session.Association.Kind == "squad_desk") &&
		session.Roles.Execution == protocol.ConversationExecutionTeam
}

// isFixedRosterSession reports whether the Node rejects set_session_team
// on this session because its directory contact determines the roster.
func isFixedRosterSession(session protocol.Session) bool {
	return isDirectoryTeamSession(session) || isDefaultDirectoryTeamSession(session)
}

func (r *Runtime) withComposerTeamAttempt(session protocol.Session, comp *composer.State, retried bool, done func(protocol.Session)) {
	directoryRoleSession := isDirectoryRoleSession(session)
	fixedRoster := isFixedRosterSession(session)
	if directoryRoleSession || (session.Association.IsDirectoryDiscussion() && !fixedRoster) {
		if r.teams != nil {
			if state := r.teams.composers[session.ID.String()]; state != nil {
				if state.pending != nil && state.pending.Kind == "set_session_team" {
					state.pending = nil
				}
				state.selecting = false
				state.selection = nil
			}
		}
		done(session)
		return
	}
	if fixedRoster && comp.Team != selectedTeam(session.Roles) {
		if r.teams != nil {
			if state := r.teams.composers[session.ID.String()]; state != nil {
				if state.pending != nil && state.pending.Kind == "set_session_team" {
					state.pending = nil
				}
				state.selecting = false
				state.selection = nil
			}
		}
		done(session)
		return
	}
	if r.teams == nil || delegated(session) {
		if !delegated(session) {
			done(session)
		} else {
			r.discardUnsubmitted(session.ID.String())
		}
		return
	}
	id := session.ID.String()
	state := r.teams.composers[id]
	if state == nil {
		for key, draft := range r.teams.composers {
			if draft.composer == comp {
				state = draft
				delete(r.teams.composers, key)
				break
			}
		}
		if state == nil {
			state = &teamComposer{composer: comp, revision: session.Revision}
		}
		r.teams.composers[id] = state
	}
	if fixedRoster {
		if state.pending != nil && state.pending.Kind == "set_session_team" {
			state.pending = nil
		}
		state.selecting = false
		state.selection = nil
	}
	if state.saving {
		state.waiters = append(state.waiters, func(ok bool) {
			if ok {
				if current, exists := r.session(id); exists {
					r.withComposerTeam(current, comp, done)
				}
			}
		})
		return
	}
	var command protocol.Command
	var err error
	if state.pending != nil {
		command = *state.pending
	} else if !fixedRoster && (state.selecting || selectedTeam(session.Roles) != comp.Team) {
		command, err = r.teamSelectionCommand(session, comp)
	} else {
		models, modelErr := selectedMemberModels(comp, r.models(), session.Roles)
		if modelErr != nil {
			r.enqueue(func(c *ui.Context) {
				if !r.failUnsubmitted(c, id, modelErr) {
					r.report(c, modelErr, "session_changed")
				}
			})
			return
		}
		// Preserve the frozen roster while changing a member's override in place.
		for _, role := range session.Roles.Profiles {
			before, beforeOK := session.Roles.Models[role.ID]
			after, afterOK := models[role.ID]
			if beforeOK != afterOK || beforeOK && !reflect.DeepEqual(before, after) {
				var value *protocol.RoleModel
				if afterOK {
					copy := after
					value = &copy
				}
				command = protocol.Command{Kind: "set_session_member_model", Data: protocol.CommandSetSessionMemberModelPayload{Session: session.ID, ExpectedRevision: session.Revision, Role: role.ID, Model: value}}
				break
			}
		}
	}
	if err != nil {
		if faultCode(err) == protocol.ErrorCodeNotFound {
			r.reconcileNotFoundTeamSelection(id, comp, state, false)
		}
		r.enqueue(func(c *ui.Context) {
			if !r.failUnsubmitted(c, id, err) {
				r.report(c, err, "session_changed")
			}
		})
		return
	}
	if command.Kind == "" {
		state.observed = composerTeamKey(comp)
		state.revision = session.Revision
		done(session)
		return
	}
	if state.pending == nil {
		state.baseConfig = session.Config
	}
	state.saving = true
	r.executeScoped("session-team/"+id, command, func(c *ui.Context, out protocol.Output, err error) {
		state.saving = false
		if teamOutcome(err) == kit.Uncertain {
			state.pending = &command
		} else {
			state.pending = nil
		}
		if err == nil {
			updated, valid := detail[protocol.Session](out.Data)
			if !valid || updated.ID != session.ID || updated.Revision == 0 {
				err = fileActionFault(protocol.ErrorCodeOutcomeUnknown, "session team result is unavailable")
				state.pending = &command
			} else {
				if current, exists := r.session(id); !exists || updated.Revision > current.Revision {
					r.admittedSessions[id] = updated
				}
				state.selecting = false
				state.selection = nil
			}
		}
		waiters := state.waiters
		state.waiters = nil
		if err != nil {
			if !retried && state.pending == nil && faultCode(err) == protocol.ErrorCodeRevisionConflict {
				current, exists := r.session(id)
				teamRefreshed := false
				if state.selection != nil {
					found := false
					for _, tm := range r.snapshot().Teams {
						if tm.ID == state.selection.ID {
							found = true
							if state.selection.Revision == nil || *state.selection.Revision != tm.Revision {
								rev := tm.Revision
								state.selection = &protocol.TeamSelection{ID: tm.ID, Revision: &rev}
								teamRefreshed = true
							}
							break
						}
					}
					if !found {
						state.selection = nil
					}
				}
				if exists && (current.Revision > session.Revision || teamRefreshed) {
					state.waiters = append(waiters, state.waiters...)
					r.withComposerTeamAttempt(current, comp, true, done)
					return
				}
			}
			if state.pending == nil {
				state.selecting = false
				state.selection = nil
			}
			// Reconcile stale deleted team selection on ErrorCodeNotFound
			// so subsequent sends do not loop on the missing catalog entry.
			if faultCode(err) == protocol.ErrorCodeNotFound && command.Kind == "set_session_team" {
				r.reconcileNotFoundTeamSelection(id, comp, state, true)
			}
			if !r.failUnsubmitted(c, id, err) {
				r.report(c, err, "session_changed")
			}
			for _, waiter := range waiters {
				waiter(false)
			}
			return
		}
		current, _ := r.session(id)
		effort := ""
		if chosen := comp.Chosen(r.models()); chosen.Reasoning {
			effort = comp.EffortName(nil, chosen)
		}
		if config, _, err := r.composerConfig(id, comp, composer.Message{Model: comp.Model, Effort: effort, Features: comp.Features, Mode: comp.Mode, Permission: comp.Permission}); err == nil {
			r.applyComposer(comp, composerConfigAfterTeam(state.baseConfig, config, current.Config))
			baseline, _ := json.Marshal(current.Config)
			r.composerObserved[id] = string(baseline)
			r.composerRevisions[id] = current.Revision
		}
		r.project()
		r.withComposerTeam(current, comp, done)
		for _, waiter := range waiters {
			waiter(true)
		}
	})
}

func (r *Runtime) reconcileNotFoundTeamSelection(id string, comp *composer.State, state *teamComposer, fromServer bool) {
	state.selecting = false
	state.selection = nil
	snap := r.snapshot()
	hasTeam := func(tid string) bool {
		if tid == "" || tid == defaultTeamID {
			return true
		}
		for _, tm := range snap.Teams {
			if tm.ID.String() == tid {
				return true
			}
		}
		return false
	}
	current, exists := r.session(id)
	changed := false
	if !hasTeam(comp.Team) || (fromServer && comp.Team != "" && comp.Team != defaultTeamID) {
		fallback := ""
		if exists {
			candidate := selectedTeam(current.Roles)
			if candidate != comp.Team && hasTeam(candidate) {
				fallback = candidate
			}
		}
		if comp.Team != fallback {
			comp.Team = fallback
			changed = true
		}
	}
	if changed {
		state.observed = composerTeamKey(comp)
		r.project()
	}
}

func composerMemberModel(choice *composer.MemberModel, models []composer.Model) (*protocol.RoleModel, error) {
	if choice == nil {
		return nil, nil
	}
	state := composer.New(choice.Model)
	state.Effort = choice.Effort
	effort := ""
	if chosen := state.Chosen(models); chosen.Reasoning {
		effort = state.EffortName(nil, chosen)
	}
	model, err := modelDraft(choice.Model, effort, nil)
	if model != nil && !choice.InheritFeatures {
		features := maps.Clone(choice.Features)
		model.Features = &features
	}
	return model, err
}

func (r *Runtime) teamSelectionCommand(session protocol.Session, comp *composer.State) (protocol.Command, error) {
	value := protocol.CommandSetSessionExecutionPayload{Session: session.ID, ExpectedRevision: session.Revision, Execution: protocol.ConversationExecutionTeam, Models: map[protocol.RoleID]protocol.RoleModel{}}
	snapshot := r.controller.Snapshot()
	roles := protocol.DefaultRoleSnapshot()
	roles.Profiles = snapshot.Roles
	if comp.Team == "" {
		value.Execution = protocol.ConversationExecutionModel
	} else if comp.Team != defaultTeamID {
		id, err := protocol.ParseTeamID(comp.Team)
		if err != nil {
			return protocol.Command{}, err
		}
		for _, team := range snapshot.Teams {
			if team.ID == id {
				revision := team.Revision
				value.Team = &protocol.TeamSelection{ID: id, Revision: &revision}
				roles.Profiles = nil
				for _, role := range snapshot.Roles {
					if slices.Contains(team.Members, role.ID) {
						roles.Profiles = append(roles.Profiles, role)
					}
				}
				break
			}
		}
		if value.Team == nil {
			return protocol.Command{}, fileActionFault(protocol.ErrorCodeNotFound, "selected team is unavailable")
		}
	}
	if value.Execution == protocol.ConversationExecutionTeam {
		models, err := selectedMemberModels(comp, r.models(), roles)
		if err != nil {
			return protocol.Command{}, err
		}
		value.Models = models
	}
	if r.teams != nil {
		if state := r.teams.composers[session.ID.String()]; state != nil && state.selection != nil && state.selection.ID.String() == comp.Team {
			value.Team = state.selection
		}
	}

	return protocol.Command{Kind: "set_session_team", Data: value}, nil
}

func (r *Runtime) teamReferences(cv *viewmodel.Conversation, _ *composer.State) []composer.Reference {
	var agents []composer.Reference
	snapshot := r.snapshot()
	roles := snapshot.Roles
	if session, ok := r.session(cv.ID); ok {
		roles = session.Roles.Profiles
	} else if cv.Directory != nil {
		contact := cv.Directory
		roles = slices.DeleteFunc(slices.Clone(roles), func(role protocol.RoleProfile) bool {
			if contact.Kind == protocol.DirectoryBot {
				return role.ID.String() != contact.ID
			}
			if contact.Kind == protocol.DirectoryTeam && contact.ID == protocol.DefaultTeamContactID {
				return false
			}
			for _, team := range snapshot.Teams {
				if team.ID.String() == contact.ID {
					return !slices.Contains(team.Members, role.ID)
				}
			}
			return true
		})
	}
	for _, role := range roles {
		encoded, _ := json.Marshal(protocol.RoleReference{ID: role.ID, Revision: role.Revision})
		agents = append(agents, composer.Reference{ID: role.ID.String(), Kind: composer.Agent, Label: role.Name, Description: role.Description, Icon: icons.Bot, Insert: string(encoded)})
	}
	rows := []composer.Reference{}
	if len(agents) > 0 {
		rows = append(rows, composer.Reference{ID: "agents", Kind: composer.Page, Label: "reference_agents", Description: "reference_agents_description", Key: true, Alias: "agents", Group: "reference_group_context", Icon: icons.Bot, Children: agents})
	}
	rows = append(rows, r.pluginReferences()...)
	return append(rows, r.skillReferences(cv)...)
}
