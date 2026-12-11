package conversation

import (
	"github.com/egoist/mygo/ui"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/markdown"
)

// MyGo retains Key and the last row builder on ListState. Both refer to this
// list, which can drop its frame data without losing MyGo's scroll anchor.
type transcriptList struct {
	layout  ui.ListState
	row     func(int)
	nav     *navigation
	frame   transcriptFrame
	mounted bool
}

type transcriptFrame struct {
	state    *State
	c        *ui.Context
	id       string
	turns    []Turn
	session  *Session
	actions  Actions
	aside    float32
	linkIcon func(string, float32) (markdown.InlineObject, bool)
	image    func(Image) Image
}

// List returns the list state of a conversation.
func (s *State) List(id string) *ui.ListState { return &s.listOf(id).layout }

func (s *State) listOf(id string) *transcriptList {
	if l := s.lists[id]; l != nil {
		return l
	}
	l := &transcriptList{}
	l.layout.FollowEnd, l.layout.Key = true, l.key
	l.row = l.buildRow
	s.lists[id] = l
	return l
}

func (s *State) bindTranscript(c *ui.Context, id string, turns []Turn, sess *Session, actions Actions) *transcriptList {
	l := s.listOf(id)
	if l.frame.state == nil {
		s.boundLists = append(s.boundLists, l)
	}
	l.frame = transcriptFrame{state: s, c: c, id: id, turns: turns, session: sess, actions: actions, aside: s.Aside, linkIcon: s.md.LinkIcon}
	if sess != nil {
		l.frame.image = sess.ResolveImage
	}
	l.mounted = true
	return l
}

// FinishFrame drops the render bindings of lists and rails not built in this
// view pass. Call it once after building all panes and overlays. Mounted lists
// keep their bindings because MyGo can build more rows during layout.
func (s *State) FinishFrame() {
	s.navigated = nil
	bound := s.boundLists[:0]
	for _, l := range s.boundLists {
		if u := l.nav; u != nil {
			if !u.mounted {
				u.c, u.transcript = nil, nil
			}
			u.mounted = false
		}
		if l.mounted {
			l.mounted = false
			bound = append(bound, l)
		} else {
			s.CloseImages(l.frame.id)
			l.frame = transcriptFrame{}
		}
	}
	clear(s.boundLists[len(bound):])
	s.boundLists = bound
}

func (l *transcriptList) key(i int) any {
	if i >= 0 && i < len(l.frame.turns) {
		return l.frame.turns[i].ID
	}
	return i
}

func (l *transcriptList) buildRow(i int) {
	f := &l.frame
	if i < 0 || i >= len(f.turns) {
		return
	}
	s := f.state
	session, icon, image := s.renderSession, s.md.LinkIcon, s.resolveImage
	s.renderSession, s.md.LinkIcon, s.resolveImage = f.id, f.linkIcon, f.image
	defer func() {
		s.renderSession, s.md.LinkIcon, s.resolveImage = session, icon, image
	}()
	// Row actions can keep a turn, but must not keep the whole slice alive
	// through a pointer into its backing array.
	t := f.turns[i]
	s.turn(f.c, f.id, i, &t, len(f.turns), f.session, f.actions)
}
