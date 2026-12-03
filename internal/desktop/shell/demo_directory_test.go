package shell

import (
	"slices"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/preview"
	"github.com/egoist/mygo/ui"
)

func TestDemoDirectoryScenes(t *testing.T) {
	en := func(key string, args ...any) string { return i18n.In("en", key, args...) }
	for _, mode := range []string{"light", "dark"} {
		t.Run(mode, func(t *testing.T) {
			a := New(preview.Load())
			a.Settings.Model.DemoMode = true
			tt := ui.NewTesterWith(a.View, 1440, 1100, opaque)
			tt.SetLocale("en")
			tt.SetDark(mode == "dark")
			tt.Frame()
			settle(tt)

			if len(a.Data.Directory) == 0 {
				t.Fatal("no Bot directory contact")
			}
			contact := a.Data.Directory[0]
			clickSidebarRow(t, tt, contact.Name)
			tt.Move(1300, 300)
			settle(tt)
			discussion := a.Data.Find(a.Sidebar.Selected)
			if discussion == nil || discussion.FreshDirectory || !discussion.Directory.Matches(&contact) ||
				len(discussion.Turns) == 0 || !tt.HasText(discussion.Turns[0].User) {
				t.Fatalf("directory did not reopen its discussion: %q", tt.Texts())
			}
			snapshot(t, tt, "demo-bot-discussion-"+mode)
			rightClickSidebarRow(t, tt, contact.Name)
			if err := tt.ChooseMenuItem(en("directory_new_chat")); err != nil {
				t.Fatal(err)
			}
			settle(tt)
			draft := a.Data.Find(a.Sidebar.Selected)
			if draft == nil || !draft.FreshDirectory || !draft.Directory.Matches(&contact) || draft.Bot == nil ||
				a.Composer(draft.ID).Host != contact.Node || tt.HasText(en("welcome_title")) {
				t.Fatalf("directory did not open its Bot welcome: %q", tt.Texts())
			}
			snapshot(t, tt, "demo-bot-"+mode)

			group := slices.IndexFunc(a.Data.Unassigned, func(c *preview.Conversation) bool {
				return slices.ContainsFunc(c.Queue, func(q composer.Queued) bool { return q.NoEdit })
			})
			if group < 0 {
				t.Fatal("no group chat has a non-editable queue row")
			}
			chat := a.Data.Unassigned[group]
			clickSidebarRow(t, tt, chat.Title)
			settle(tt)
			for _, turn := range chat.Turns {
				names := []string{turn.InputSpeaker.Name, turn.Reply.Speaker.Name}
				for _, segment := range turn.Segments {
					for _, input := range segment.Inputs {
						names = append(names, input.Speaker.Name)
					}
				}
				for _, name := range names {
					if name != "" && !tt.HasText(name) {
						t.Errorf("participant %q not displayed", name)
					}
				}
			}
			clickButton(t, tt, en("queue_messages_count", "count", len(chat.Queue)))
			tt.Move(1300, 300)
			settle(tt)
			for _, q := range chat.Queue {
				row, ok := tt.Find(q.Text)
				if !ok {
					t.Errorf("queued text %q not displayed", q.Text)
					continue
				}
				edit := slices.ContainsFunc(tt.AccessAll(), func(e ui.AccessInfo) bool {
					return e.Role == ui.RoleButton && e.Name == en("queue_edit") && !e.Offscreen &&
						e.Bounds.Y < row.Y+row.H && row.Y < e.Bounds.Y+e.Bounds.H
				})
				if edit == q.NoEdit {
					t.Errorf("queue row %q has Edit = %v, want %v", q.Text, edit, !q.NoEdit)
				}
			}
			snapshot(t, tt, "demo-group-"+mode)

			review := slices.IndexFunc(a.Data.Notices, func(n *preview.Notice) bool {
				c := a.Data.Find(n.Session)
				return c != nil && c.OwnerReview
			})
			if review < 0 {
				t.Fatal("no notice opens an owner review")
			}
			notice := a.Data.Notices[review]
			if c := a.Data.Find(notice.Session); tt.HasText(c.Title) {
				t.Fatalf("owner review %q leaked into the ordinary sidebar", c.Title)
			}
			clickButton(t, tt, en("notifications"))
			settle(tt)
			click(t, tt, notice.Title)
			settle(tt)
			shown := a.Data.Find(notice.Session)
			if a.Sidebar.Selected != shown.ID || shown.Waiting.Question == nil || !tt.HasText(shown.Waiting.Question.Prompt) || !notice.Read {
				t.Fatalf("notice did not open its pending review: %q", tt.Texts())
			}
			clickButton(t, tt, en("question_reply"))
			tt.Move(1300, 300)
			settle(tt)
			if !tt.HasText(en("plan_execute_confirm")) {
				t.Fatal("the pending plan has no confirmation")
			}
			snapshot(t, tt, "demo-owner-review-"+mode)
		})
	}
}
