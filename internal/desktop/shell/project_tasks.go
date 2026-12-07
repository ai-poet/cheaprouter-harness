package shell

import (
	"context"
	"strconv"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/icons"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type ProjectTaskActions struct {
	Revision func() (inventory, board uint64)
	Read     func(*string, func(protocol.ProjectTaskBoardView, bool)) context.CancelFunc
	Create   func(protocol.CreateProjectTodoInput, func(bool))
	Start    func(protocol.StartProjectTaskInput, string, func(bool))
	Checking func(item uint64) bool // zero is the create action
	Open     func(protocol.SessionID)
	Worktree string // the path used to enter this overview, if any
}

type projectTaskBoard struct {
	shown, loaded, failed, refresh bool
	inventory, revision            uint64
	cancel                         context.CancelFunc
	data                           protocol.ProjectTaskBoardView
	create, start                  projectTaskForm
}

type projectTaskForm struct {
	open, busy                  bool
	item                        uint64 // zero creates a card
	title, description          string
	criteria                    string
	recipient, mode, permission string
	worktree                    string
}

func (b *projectTaskBoard) hide() {
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
		b.refresh = true
	}
}

func (b *projectTaskBoard) load(actions *ProjectTaskActions) {
	inventory, revision := actions.Revision()
	if b.cancel != nil || (!b.refresh && (b.loaded || b.failed) && b.inventory == inventory && b.revision == revision) {
		return
	}
	b.inventory, b.revision, b.refresh = inventory, revision, false
	var oldest uint64
	if len(b.data.Items) != 0 {
		oldest = b.data.Items[len(b.data.Items)-1].BoardItem
	}
	b.read(actions, nil, nil, oldest)
}

func (b *projectTaskBoard) read(actions *ProjectTaskActions, before *string, loaded []protocol.ProjectTaskWork, oldest uint64) {
	b.cancel = actions.Read(before, func(data protocol.ProjectTaskBoardView, ok bool) {
		b.cancel = nil
		b.failed = !ok
		if ok {
			data.Items = append(loaded, data.Items...)
			// Invalidation also refreshes older pages already visible on the
			// board. Keep the old rows until the loaded range is current.
			if data.NextBefore != nil && len(data.Items) > 0 && data.Items[len(data.Items)-1].BoardItem > oldest && oldest != 0 {
				b.read(actions, data.NextBefore, data.Items, oldest)
				return
			}
			b.data, b.loaded = data, true
		}
	})
}

func (b *projectTaskBoard) view(c *ui.Context, actions *ProjectTaskActions, project *viewmodel.Project) {
	t := func(key string) string { return i18n.T(c, key) }
	if project.Offline {
		kit.Result(c, kit.ResultProps{Icon: icons.ListChecks, Title: t("resource_offline")}).FillWidth()
		return
	}
	b.shown = true
	b.load(actions)
	ui.Row(c.Key("actions")).AlignItems(ui.Center).Gap(8).Wrap().Children(func() {
		label := t("project_tasks_new")
		kit.SecondaryLook(c, ui.ButtonBase(c.Key("new")).Label(label)).Disabled(b.create.busy || b.start.busy).
			Children(func() { ui.Text(c, label).FontSize(14) }).OnClick(func() {
			b.start.open, b.create.open = false, true
		})
		if b.cancel != nil {
			kit.Busy(c)
		} else if b.failed {
			kit.TextAction(c.Key("retry"), t("settings_retry"), false).OnClick(func() { b.refresh = true })
		}
	})
	if !b.loaded {
		return
	}
	kit.List(c.Key("items"), len(b.data.Items), func(i int) {
		item := b.data.Items[i]
		key := c.Key("item").Key(strconv.FormatUint(item.BoardItem, 10))
		p := theme.Of(c)
		ui.Column(key).Gap(6).Padding(kit.RowPad, 0).FillWidth().Children(func() {
			ui.Row(key.Key("heading")).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(key.Key("title"), item.Title).FontSize(14).FontWeight(600).MinWidth(0)
				ui.Spacer(key)
				ui.Text(key.Key("status"), t(projectTaskStatus(item.State))).FontSize(13).TextColor(p.MutedForeground)
			})
			if item.Message != "" {
				ui.Text(key.Key("message"), item.Message).FontSize(14).TextColor(p.Description())
			}
			if len(item.AcceptanceCriteria) != 0 {
				ui.Text(key.Key("criteria-label"), t("project_tasks_criteria")).FontSize(13).FontWeight(600)
				for i, criterion := range item.AcceptanceCriteria {
					ui.Text(key.Key("criterion").Key(i), criterion).FontSize(14).TextColor(p.Description())
				}
			}
			if item.State == protocol.ProjectTaskWorkTodo && item.BoardItem != 0 || item.Session != nil {
				ui.Row(key.Key("actions")).Gap(8).Wrap().Children(func() {
					if item.State == protocol.ProjectTaskWorkTodo && item.BoardItem != 0 {
						kit.TextAction(key.Key("start"), t("project_tasks_dispatch"), b.create.busy || b.start.busy || b.failed).OnClick(func() {
							if b.start.item != item.BoardItem {
								b.start = projectTaskForm{
									item: item.BoardItem, title: item.Title, mode: string(protocol.WorkModeCode),
									permission: string(protocol.PermissionAsk), worktree: actions.Worktree,
								}
							}
							b.create.open, b.start.open = false, true
						})
					}
					if item.Session != nil {
						kit.TextAction(key.Key("open"), t("notification_open_conversation"), false).
							OnClick(func() { actions.Open(*item.Session) })
					}
				})
			}
		})
	}, func() {
		kit.Result(c, kit.ResultProps{Icon: icons.ListChecks, Title: t("project_tasks_empty")}).FillWidth()
	})
	if b.data.NextBefore != nil {
		kit.TextAction(c.Key("more"), t("project_tasks_more"), b.cancel != nil || b.refresh).
			OnClick(func() { b.read(actions, b.data.NextBefore, b.data.Items, 0) })
	}
}

func projectTaskStatus(state protocol.ProjectTaskWorkState) string {
	switch state {
	case protocol.ProjectTaskWorkTodo:
		return "project_tasks_todo"
	case protocol.ProjectTaskWorkQueued, protocol.ProjectTaskWorkInProgress:
		return "project_tasks_in_progress"
	case protocol.ProjectTaskWorkNeedsInput:
		return "project_tasks_needs_input"
	case protocol.ProjectTaskWorkSubmitted:
		return "project_tasks_done"
	case protocol.ProjectTaskWorkFailed:
		return "project_tasks_failed"
	default:
		return "host_unknown"
	}
}

func (b *projectTaskBoard) dialog(c *ui.Context, actions *ProjectTaskActions, project *viewmodel.Project) {
	f := &b.create
	if b.start.open {
		f = &b.start
	} else if !f.open {
		return
	}
	t := func(key string) string { return i18n.T(c, key) }
	create := f.item == 0
	title, submit := t("project_tasks_dispatch"), t("project_tasks_dispatch")
	if create {
		title, submit = t("project_tasks_new"), t("settings_save")
	}
	checking := actions.Checking(f.item)
	if checking {
		submit = t("project_tasks_check")
	}
	locked := f.busy || checking
	kit.Dialog(c, &f.open, func() {
		ui.Text(c.Key("title"), title).FontSize(16).FontWeight(600)
		var start protocol.StartProjectTaskInput
		var ready bool
		ui.Scroll(c.Key("fields")).Grow(1).Shrink(1).Gap(12).Children(func() {
			if create {
				label := t("project_tasks_title")
				kit.Field(c, "title-field", label, "", func() {
					ui.TextInput(c.Key("title-input"), &f.title).FillWidth().Label(label).Disabled(locked)
				})
				projectTaskText(c, "description", t("project_tasks_description"), &f.description, locked)
				projectTaskText(c, "criteria", t("project_tasks_criteria"), &f.criteria, locked)
				ready = strings.TrimSpace(f.title) != ""
			} else {
				ui.Text(c.Key("task-title"), f.title).FontSize(14).FontWeight(600)
				start, ready = b.dispatchFields(c, project, f, locked)
			}
		})
		ui.Row(c.Key("footer")).Gap(8).Justify(ui.End).Children(func() {
			kit.TextAction(c.Key("cancel"), t("settings_cancel"), f.busy).OnClick(func() { f.open = false })
			kit.Primary(c.Key("submit"), submit, f.busy || (!checking && !ready)).OnClick(func() {
				f.busy = true
				done := func(ok bool) {
					b.refresh = true
					f.busy = false
					if ok {
						*f = projectTaskForm{}
					}
				}
				if create {
					actions.Create(protocol.CreateProjectTodoInput{
						Title: strings.TrimSpace(f.title), Message: strings.TrimSpace(f.description),
						AcceptanceCriteria: projectTaskCriteria(f.criteria),
					}, done)
				} else {
					// Retain the item key for resolution even if a refreshed board
					// no longer shows the card as To do.
					item := f.item
					start.Item = &item
					actions.Start(start, f.worktree, done)
				}
			})
		})
	})
}

func projectTaskText(c *ui.Context, key, label string, value *string, locked bool) {
	kit.Field(c, key, label, "", func() {
		ui.TextArea(c.Key(key+"-input"), value).FillWidth().MinHeight(64).Label(label).Disabled(locked)
	})
}

func projectTaskCriteria(value string) []string {
	var result []string
	for line := range strings.SplitSeq(value, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			result = append(result, line)
		}
	}
	return result
}

func (b *projectTaskBoard) dispatchFields(c *ui.Context, project *viewmodel.Project, f *projectTaskForm, locked bool) (protocol.StartProjectTaskInput, bool) {
	t := func(key string) string { return i18n.T(c, key) }
	options := []kit.SelectOption{{Label: t("project_tasks_select_recipient")}}
	recipients := make(map[string]protocol.StartProjectTaskInput, len(b.data.Roles)+len(b.data.Teams))
	for _, role := range b.data.Roles {
		id, err := protocol.ParseRoleID(role.ID)
		if err == nil {
			key := "role/" + role.ID
			recipients[key] = protocol.StartProjectTaskInput{Role: &protocol.RoleReference{ID: id, Revision: role.Revision}}
			options = append(options, kit.SelectOption{Value: key, Label: role.Name + " · " + t("project_tasks_bot")})
		}
	}
	for _, team := range b.data.Teams {
		id, err := protocol.ParseTeamID(team.ID)
		if err == nil {
			key := "team/" + team.ID
			recipients[key] = protocol.StartProjectTaskInput{Team: &protocol.TeamSelection{ID: id, Revision: &team.Revision}}
			options = append(options, kit.SelectOption{Value: key, Label: team.Name + " · " + t("project_tasks_team")})
		}
	}
	label := t("project_tasks_recipient")
	kit.Field(c, "recipient", label, "", func() {
		control, _ := kit.SelectField(c.Key("recipient-input"), "recipient", &f.recipient, kit.SelectProps{Label: label, Options: options, Disabled: locked})
		control.FillWidth()
	})
	projectTaskSelect(c, "mode", t("project_tasks_mode"), &f.mode,
		[]string{t("composer_mode_code"), t("composer_mode_flagship")},
		[]string{string(protocol.WorkModeCode), string(protocol.WorkModeFlagship)}, locked)
	projectTaskSelect(c, "permission", t("settings_permissions"), &f.permission,
		[]string{t("composer_permission_ask"), t("composer_permission_project"), t("composer_permission_full")},
		[]string{string(protocol.PermissionAsk), string(protocol.PermissionProject), string(protocol.PermissionFull)}, locked)
	names, paths := []string{t("project_tasks_default_worktree")}, []string{""}
	for _, worktree := range project.Worktrees {
		if worktree.Path != "" {
			names, paths = append(names, worktree.Path), append(paths, worktree.Path)
		}
	}
	projectTaskSelect(c, "worktree", t("project_tasks_worktree"), &f.worktree, names, paths, locked)
	start, selected := recipients[f.recipient]
	if !selected || b.failed {
		return protocol.StartProjectTaskInput{}, false
	}
	for _, item := range b.data.Items {
		if item.BoardItem == f.item && item.State == protocol.ProjectTaskWorkTodo {
			revision := item.Revision
			permission := protocol.Permission(f.permission)
			start.Revision, start.Mode, start.Permission = &revision, f.mode, &permission
			return start, true
		}
	}
	return protocol.StartProjectTaskInput{}, false
}

func projectTaskSelect(c *ui.Context, key, label string, value *string, names, values []string, locked bool) {
	kit.Field(c, key, label, "", func() {
		control, _ := kit.Select(c.Key(key+"-input"), key, label, value, names, locked, values)
		control.FillWidth()
	})
}
