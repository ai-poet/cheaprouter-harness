package live

import (
	"maps"
	"slices"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type botSpeedSave struct {
	command protocol.Command
	busy    bool
}

func composerMember(role protocol.RoleProfile, overridden bool) composer.Member {
	return composer.Member{ID: role.ID.String(), Name: role.Name, Description: role.Description,
		Avatar: roleAvatar(role.Appearance), Overridden: overridden}
}

func directoryModelBase(comp *composer.State, defaults *protocol.SessionConfig, models []composer.Model) *composer.State {
	base := composer.New(comp.Model)
	base.Features, base.Effort = comp.Features, comp.Effort
	if defaults != nil {
		if base.Model == "" {
			base.Model = modelKey(defaults.Provider, defaults.Model)
			for _, model := range models {
				if model.ID == base.Model {
					i := slices.Index(model.Efforts, effortName(defaults.Effort))
					if i < 0 {
						i = slices.Index(model.Efforts, model.DefaultEffort)
					}
					base.Effort = float64(max(0, i))
					break
				}
			}
		}
		base.Features = defaults.Features
	}
	return base
}

func (r *Runtime) projectRecipientCard(cv *viewmodel.Conversation, comp *composer.State, ctx *composer.Context) {
	id := ""
	if r.canDispatchBot(cv, comp) {
		id = comp.DirectBot()
	}
	direct := id != ""
	if !direct && cv.Directory != nil && cv.Directory.Kind == protocol.DirectoryBot {
		id = cv.Directory.ID
	}
	if id == "" {
		return
	}
	snapshot := r.snapshot()
	i := slices.IndexFunc(snapshot.Roles, func(role protocol.RoleProfile) bool { return role.ID.String() == id })
	if i < 0 {
		if cv.Directory != nil {
			ctx.Bot = &composer.Member{ID: id, Name: cv.Directory.Name, Avatar: cv.Directory.Avatar}
		}
		return
	}
	role := snapshot.Roles[i]
	member := composerMember(role, false)
	ctx.Bot = &member
	if !direct && comp.Model != "" {
		return
	}
	base := directoryModelBase(composer.New(""), snapshot.Defaults.Config, ctx.Models)
	ctx.BotModel = memberChoice(base, role, protocol.DefaultRoleSnapshot(), ctx.Models)
	if r.teams == nil {
		return
	}
	if save := r.teams.botSpeeds[role.ID]; save != nil && save.busy {
		ctx.SendBlocked = true
	}
	if role.Source != nil || !r.controller.Connected() || r.draftSubmitted(cv) {
		return
	}
	model := ctx.BotModel
	ctx.SaveBotSpeed = func(speed string) {
		r.saveBotSpeed(role, model, snapshot.Defaults.Config, speed)
	}
}

func botSpeedCommand(role protocol.RoleProfile, choice *composer.MemberModel, defaults *protocol.SessionConfig, speed string) protocol.Command {
	var model protocol.RoleModel
	if role.Model != nil {
		model = *role.Model
	} else {
		if defaults == nil {
			return protocol.Command{}
		}
		model = protocol.RoleModel{Provider: defaults.Provider, Model: defaults.Model, Effort: &defaults.Effort}
	}
	if choice.Model != modelKey(model.Provider, model.Model) || strings.TrimSpace(model.Model) == "" {
		return protocol.Command{}
	}
	features := maps.Clone(choice.Features)
	if features == nil {
		features = map[string]string{}
	}
	if speed == "" {
		delete(features, "speed")
	} else {
		features["speed"] = speed
	}
	model.Features = &features
	role.Model = &model
	return protocol.Command{Kind: "put_role", Data: protocol.CommandPutRolePayload{Role: role, ExpectedRevision: role.Revision}}
}

func (r *Runtime) saveBotSpeed(role protocol.RoleProfile, choice *composer.MemberModel, defaults *protocol.SessionConfig, speed string) {
	save := r.teams.botSpeeds[role.ID]
	if save == nil {
		if choice.Features["speed"] == speed {
			return
		}
		command := botSpeedCommand(role, choice, defaults, speed)
		if command.Kind == "" {
			return
		}
		save = &botSpeedSave{command: command}
		r.teams.botSpeeds[role.ID] = save
	}
	if save.busy {
		return
	}
	save.busy = true
	r.teamCommand("bot-speed/"+role.ID.String(), save.command, false, "teams_role_saved", func(outcome kit.Outcome) {
		save.busy = false
		if outcome != kit.Uncertain {
			delete(r.teams.botSpeeds, role.ID)
		}
	})
}
