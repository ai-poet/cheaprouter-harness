package live

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestDiscussionApprovalNoticeShowsGroupAndBot(t *testing.T) {
	node := protocol.NodeID{1}
	group := protocol.NewSessionID()
	wait := client.DiscussionApproval{Session: group, Title: "Source discussion", Bot: "Named Bot"}
	notice := Notices([]client.Notice{{
		ID:   client.NoticeID{Node: node, Target: client.NoticeTarget{Kind: "session", Session: group}},
		Kind: "approval", Session: &group, Discussion: &wait,
	}})[0]
	if notice.Session != group.String() || notice.Node != node.String() || notice.Kind != viewmodel.NoticeApproval {
		t.Fatalf("projected approval opened the wrong conversation: %+v", notice)
	}
	_, body := noticeText(notice, "en")
	if !strings.Contains(body, wait.Title) || !strings.Contains(body, wait.Bot) || strings.Contains(body, group.String()) {
		t.Fatalf("approval notice body = %q", body)
	}
}

func TestGroupApprovalCardDecidesWithoutLeavingCurrentConversation(t *testing.T) {
	for _, action := range []struct{ label, decision string }{
		{"approval_allow_once", "approve"}, {"approval_reject", "deny"},
	} {
		t.Run(action.decision, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			snapshot := selectionSnapshot("Current conversation", "Source discussion")
			current, group := snapshot.Sessions[0].ID, snapshot.Sessions[1].ID
			source := &snapshot.Sessions[1]
			source.Association = &protocol.ConversationAssociation{Directory: protocol.DirectoryTeam}
			run := protocol.DefaultConversationRun()
			run.Session, run.Turn, run.Status = group, protocol.NewTurnID(), protocol.ConversationStatusRunning
			run.Kind, run.Sequence, run.Revision = protocol.ConversationRunKindTask, 1, 1
			run.Speaker = &protocol.ConversationSpeaker{Kind: protocol.ConversationSpeakerBot, ID: "bot", Name: "Named Bot"}
			run.Silent = true // Silence suppresses notices, not a valid approval card.
			source.Activity.Run, source.Activity.Waiting = &run, new(protocol.ActivityWaitingApproval)
			approval := protocol.DefaultConversationApproval()
			approval.ID, approval.Session, approval.Turn = protocol.NewApprovalID(), group, run.Turn
			approval.State, approval.Entry, approval.CanRemember = protocol.ConversationApprovalStatePending, "tool-entry", true
			call := protocol.DefaultConversationPartToolCallPayload()
			call.Name = "Fixture tool"
			observed := protocol.DefaultConversationSnapshot()
			observed.Node, observed.Sequence, observed.Page.Session = snapshot.Node, 1, group
			observed.Page.Revision = 1
			observed.Page.Runs = []protocol.ConversationRun{run}
			observed.Page.Approvals = []protocol.ConversationApproval{approval}
			observed.Page.Entries = []protocol.ConversationEntry{{ID: approval.Entry, Turn: run.Turn, Sequence: 1, Author: "assistant",
				Parts: []protocol.ConversationPart{{Kind: "tool_call", Data: call}}}}
			submitted := make(chan protocol.CommandResolveApprovalPayload, 1)
			transport := &conversationTestTransport{snapshot: snapshot, conversation: observed}
			transport.handle = func(req protocol.Request) (link.Response, bool) {
				if req.Command.Kind != "resolve_approval" {
					return link.Response{}, false
				}
				input, _ := detail[protocol.CommandResolveApprovalPayload](req.Command.Data)
				submitted <- input
				return link.Response{Output: protocol.Output{Kind: "approval", Data: approval}}, true
			}
			controller := client.New(transport)
			if err := controller.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer controller.Close()
			wake := make(chan struct{}, 1)
			stop, err := controller.WatchConversation(ctx, group, func() {
				select {
				case wake <- struct{}{}:
				default:
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			for {
				state, ok := controller.Conversation(group)
				if ok && state.Connected && state.Snapshot.Sequence == 1 {
					break
				}
				select {
				case <-wake:
				case <-ctx.Done():
					t.Fatalf("source conversation not observed: %v", state.Err)
				}
			}
			r := &Runtime{ctx: ctx, controller: controller, conversationSeen: map[protocol.SessionID]bool{},
				conversationWatches: map[protocol.SessionID]func(){group: stop}}
			r.SetApprovalAdvice(func(protocol.SessionID, protocol.TurnID, protocol.ApprovalID) (string, string) {
				t.Fatal("cross-session card accessed the approval advice source")
				return "", ""
			}, nil)
			defer r.workers.Wait()
			cv := &viewmodel.Conversation{ID: current.String(), Node: snapshot.Node.String()}
			comp := composer.New("")
			var cards []composer.Approval
			tester := ui.NewTesterWith(func(c *ui.Context) {
				theme.Apply(c, "", theme.Light)
				view := &composer.Context{Docked: true}
				r.projectInteractionStates(cv, view, "en")
				cards = view.Interactions.Approvals
				actions := &conversationActions{r: r, c: c, cv: cv, comp: comp}
				ui.Column(c).Fill().Justify(ui.End).Children(func() { composer.View(c, comp, view, actions) })
			}, 760, 460, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true, ReduceTransparency: true}})
			tester.SetLocale("en")
			tester.Frame()
			if len(cards) != 1 || cards[0].Disabled || cards[0].Remember || !strings.Contains(cards[0].Child, source.Activity.Title) ||
				!strings.Contains(cards[0].Child, run.Speaker.Name) {
				t.Fatalf("unexpected cross-session card: %+v", cards)
			}
			if err := tester.Click(i18n.In("en", "approval_live_count", "count", 1)); err != nil {
				t.Fatal(err, tester.Texts())
			}
			tester.Frame()
			if !tester.HasText(cards[0].Child + " · " + call.Name) {
				t.Fatal("source not rendered in the approval card", tester.Texts())
			}
			if err := tester.Click(i18n.In("en", action.label)); err != nil {
				t.Fatal(err, tester.Texts())
			}
			tester.Frame()
			select {
			case got := <-submitted:
				if got.FromSession == nil || *got.FromSession != current || got.Session != group || got.Approval != approval.ID || got.Decision.Kind != action.decision {
					t.Fatalf("wrong source or decision: %+v", got)
				}
			case <-ctx.Done():
				t.Fatal("card decision was not sent")
			}
		})
	}
}
