package live

import (
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/panel"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// conversationResources captures the transcript's Node and workspace separately
// from its presentation host. A child shares its parent's strip; a plugin
// mount has no shared strip and must not use the sidebar selection instead.
type conversationResources struct {
	owner         *Runtime
	view          *viewmodel.Conversation
	session, node string
	worktree      protocol.WorktreeID
	host          shell.PanelHost
	child         panel.Tab
	visible       func() bool
}

func (r *Runtime) captureConversationResources(cv *viewmodel.Conversation, visible func() bool) *conversationResources {
	source := &conversationResources{owner: r, view: cv, session: cv.ID, node: cv.Node, visible: visible}
	if current, ok := r.session(cv.ID); ok {
		source.worktree = current.Worktree
	}
	if visible != nil {
		return source // plugin content has its own details, not a shared strip
	}
	panelID := cv.ID
	if r.teams != nil {
		if parent, ok := r.teams.childParents[cv.ID]; ok {
			panelID = parent.String()
			source.child = panel.Tab{Kind: panel.Subagent, ID: cv.ID}
		}
	}
	source.host = r.App.CaptureConversationPanel(panelID, source.child)
	return source
}

func (s *conversationResources) current() bool {
	r := s.owner
	if r.ctx.Err() != nil || s.view.ID != s.session || s.view.Node != s.node || r.runtimeFor(s.node) != r {
		return false
	}
	if s.visible != nil {
		if !s.visible() {
			return false
		}
	} else if !r.App.ShowsConversationPanel(s.host) ||
		s.child != (panel.Tab{}) && (!r.App.PanelOwnsTab(s.host, s.child) || r.App.Panel.Active != s.child) {
		return false
	}
	current, ok := r.session(s.session)
	return ok && current.Worktree == s.worktree || !ok && unsentDraft(s.view) && s.worktree == (protocol.WorktreeID{})
}
