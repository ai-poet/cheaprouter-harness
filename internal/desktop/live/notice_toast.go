package live

import (
	"strconv"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

// PresentNotice shows a new notice as a toast of this window, whose body
// opens the notice's conversation, or the notification centre for a
// notice without one. A notice of a conversation the window already shows
// has no toast: the conversation tells it. The Notifier calls it on the UI
// thread between frames, for the active window only. In Demo mode the toast
// still shows, without navigation.
func (r *Runtime) PresentNotice(notice *viewmodel.Notice) {
	root := r.localRuntime()
	if session, err := protocol.ParseSessionID(notice.Session); err == nil {
		owner := root.runtimeFor(notice.Node)
		shown := owner != nil && owner.conversationSeen[session]
		// An approval card can observe a background discussion without
		// showing its transcript. That must not suppress its arrival toast.
		if notice.Bot != "" {
			shown = root.App.Page == shell.ConversationPage && root.App.Sidebar.Selected == notice.Session
		}
		if shown {
			// conversationSeen holds the conversations the last frame built.
			return
		}
	}
	root.enqueue(func(c *ui.Context) {
		title, body := noticeText(notice, i18n.Match(c.Locale()))
		kind := "info"
		switch notice.Kind {
		case viewmodel.NoticeCompleted:
			kind = "success"
		case viewmodel.NoticeFailed:
			kind = "error"
		case viewmodel.NoticeApproval:
			kind = "warning"
		}
		toastID := "notice/" + notice.ID
		if notice.Session != "" {
			// Use the notice kind, not its visual style: several kinds share "info".
			toastID = "notice/session/" + notice.Node + "/" + notice.Session + "/" + strconv.Itoa(int(notice.Kind))
		}
		toast := ui.Toast{ID: toastID, Type: kind, Title: title, Description: body, Timeout: kit.ToastDuration(c)}
		// While Demo mode shows, the window's own conversations and notices
		// wait behind the demo's: the toast tells the notice and opens nothing.
		if !root.App.Settings.DemoMode {
			toast.Data = kit.ToastBodyAction{}
			toast.Action = i18n.T(c, "notification_details")
			toast.OnAction = func() {
				if root.App.Settings.DemoMode {
					return
				}
				if notice.Session != "" {
					root.markNotice(notice.ID)
					root.App.OpenConversationOn(notice.Node, notice.Session)
				} else {
					root.App.Navigate(shell.NotificationsPage)
				}
				root.wake()
			}
		}
		c.AddToast(toast)
	})
}
