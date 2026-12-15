package live

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type telemetryTestHandler struct {
	link.Handler
	mu           sync.Mutex
	requests     []protocol.Request
	subscription *conversationTestSubscription
	reply        func(protocol.Request) (protocol.Output, error)
}

func (h *telemetryTestHandler) Subscribe(_ context.Context, node protocol.NodeID, topic protocol.Topic) (link.Subscription, error) {
	s := &conversationTestSubscription{updates: make(chan protocol.Update, 2), closed: make(chan struct{})}
	if topic.Kind == "node" {
		snap := protocol.DefaultSnapshot()
		snap.Node = node
		s.updates <- protocol.Update{Kind: "snapshot", Data: snap}
		h.mu.Lock()
		h.subscription = s
		h.mu.Unlock()
	}
	return s, nil
}

func (h *telemetryTestHandler) Dispatch(_ context.Context, node protocol.NodeID, request protocol.Request) (link.Admission, error) {
	if request.Command.Kind == "snapshot" {
		snap := protocol.DefaultSnapshot()
		snap.Node = node
		completed := make(chan link.Response, 1)
		completed <- link.Response{Output: protocol.Output{Kind: "snapshot", Data: snap}}
		close(completed)
		return link.Admission{Completion: completed}, nil
	}
	h.mu.Lock()
	h.requests = append(h.requests, request)
	reply := h.reply
	h.mu.Unlock()
	output, err := reply(request)
	if err != nil {
		var fault *protocol.Fault
		if f, ok := err.(*protocol.Fault); ok {
			fault = f
		}
		if fault != nil {
			completed := make(chan link.Response, 1)
			completed <- link.Response{Fault: fault}
			close(completed)
			return link.Admission{Completion: completed}, nil
		}
		return link.Admission{}, err
	}
	completed := make(chan link.Response, 1)
	completed <- link.Response{Output: output}
	close(completed)
	return link.Admission{Completion: completed}, nil
}

func seedTestConsent(r *Runtime) {
	value := protocol.TelemetrySettings{Errors: true, InstallationID: [16]byte{1}, Revision: 1}
	r.acceptTelemetry(r.observeTelemetry().telemetryBinding, value)
}

// Respond to the mandatory local consent check but keep upload transport
// behavior under the control of each fixture.
func confirmTestConsent(h *telemetryTestHandler) {
	previous := h.reply
	h.reply = func(req protocol.Request) (protocol.Output, error) {
		if req.Command.Kind == "read_telemetry_settings" {
			return protocol.Output{Kind: "telemetry_settings", Data: protocol.TelemetrySettings{Errors: true, InstallationID: [16]byte{1}, Revision: 1}}, nil
		}
		return previous(req)
	}
}

func TestTelemetryIncidentDiagnosticsFlow(t *testing.T) {
	const ref = "e11525db-c4b2-45ff-9b82-ff23c41f1b15"
	node := protocol.NodeID{1}
	handler := &telemetryTestHandler{}
	controller := client.New(link.NewLocal(node, node, handler))
	if err := controller.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })

	app := shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}})
	r := &Runtime{
		ctx:        t.Context(),
		controller: controller,
		App:        app,
		busy:       map[string]bool{},
		uncertain:  map[string]protocol.Request{},
	}
	seedTestConsent(r)
	tester := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		r.mu.Lock()
		queue := r.queue
		r.queue = nil
		r.mu.Unlock()
		for _, fn := range queue {
			fn(c)
		}
		ui.ToastViewportBase(c, func(ui.Element, []ui.Toast) {})
	}, 1, 1, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	pump := func() {
		r.workers.Wait()
		tester.Frame()
	}

	// Non-incident failure must not populate RecentDiagnostic.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:        protocol.ErrorCodeInternal,
			Message:     "non-incident",
			ReportRef:   ref,
			ReportOwned: true,
		}
	}
	r.command(protocol.Command{Kind: "read_telemetry_settings"}, "session_changed", nil)
	pump()
	if r.App.Settings.RecentDiagnostic != nil {
		t.Fatal("non-incident fault should not offer incident diagnostics")
	}

	// Owned incident fault populates RecentDiagnostic.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "storage transaction failed",
			ReportRef:      ref,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	r.command(protocol.Command{Kind: "read_telemetry_settings"}, "session_changed", nil)
	pump()
	if r.App.Settings.RecentDiagnostic == nil {
		t.Fatal("owned incident fault did not populate RecentDiagnostic")
	}
	at, send := r.App.Settings.RecentDiagnostic()
	if at.IsZero() || send == nil {
		t.Fatalf("RecentDiagnostic returned (%v, %v), want active callback", at, send != nil)
	}

	// Clicking incident send dispatches IncidentDiagnostics{ReportRef: ref}.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{Kind: "diagnostics_sent"}, nil
	}
	confirmTestConsent(handler)
	send()
	pump()
	pump()

	// Ordinary sendDiagnostics still sends nil Data.
	r.sendDiagnostics()
	pump()

	handler.mu.Lock()
	if len(handler.requests) != 5 || handler.requests[2].Command.Kind != "read_telemetry_settings" {
		t.Fatalf("dispatched %d requests, want a local consent check before sending (5 total)", len(handler.requests))
	}
	incidentCmd := handler.requests[3].Command
	plainCmd := handler.requests[4].Command
	handler.mu.Unlock()

	incidentData, ok := protocol.DataAs[protocol.IncidentDiagnostics](incidentCmd.Data)
	if incidentCmd.Kind != "send_diagnostics" || !ok || incidentData.ReportRef != ref {
		t.Fatalf("incident command = %+v (data=%#v), want ReportRef=%q", incidentCmd, incidentCmd.Data, ref)
	}
	if plainCmd.Kind != "send_diagnostics" || plainCmd.Data != nil {
		t.Fatalf("plain send_diagnostics must keep nil Data, got %#v", plainCmd.Data)
	}

	// Resetting telemetry identity clears RecentDiagnostic.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{
			Kind: "telemetry_settings",
			Data: protocol.TelemetrySettings{Revision: 2, Errors: true, InstallationID: [16]byte{2}},
		}, nil
	}
	r.resetTelemetry()
	pump()
	if r.App.Settings.RecentDiagnostic != nil {
		t.Fatal("resetTelemetry did not clear RecentDiagnostic")
	}

	// Turning off error telemetry via saveTelemetry also clears RecentDiagnostic.
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeUnavailable,
			Message:        "helper failed",
			ReportRef:      ref,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	r.command(protocol.Command{Kind: "read_telemetry_settings"}, "session_changed", nil)
	pump()
	if r.App.Settings.RecentDiagnostic == nil {
		t.Fatal("expected RecentDiagnostic to be populated again")
	}
	r.App.Settings.Telemetry.Draft.Errors = false
	handler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{
			Kind: "telemetry_settings",
			Data: protocol.TelemetrySettings{Revision: 3, Errors: false},
		}, nil
	}
	r.saveTelemetry()
	pump()
	if r.App.Settings.RecentDiagnostic != nil {
		t.Fatal("saveTelemetry(Errors: false) did not clear RecentDiagnostic")
	}
}

func TestTelemetryRecentDiagnosticBindingLifecycleAndPendingRecovery(t *testing.T) {
	const (
		localRef  = "11111111-2222-4333-8444-555555555555"
		remoteRef = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)
	localNode := protocol.NodeID{1}
	remoteNode := protocol.NodeID{2}
	otherNode := protocol.NodeID{3}

	newNodeClient := func(id protocol.NodeID) (*telemetryTestHandler, *client.Client) {
		h := &telemetryTestHandler{
			reply: func(protocol.Request) (protocol.Output, error) {
				return protocol.Output{Kind: "diagnostics_sent"}, nil
			},
		}
		tr := link.NewLocal(id, id, h)
		c := client.New(tr)
		if err := c.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return h, c
	}

	localHandler, localClient := newNodeClient(localNode)
	remoteHandler, remoteClient := newNodeClient(remoteNode)
	replacementHandler, replacementClient := newNodeClient(remoteNode)
	unrelatedHandler, unrelatedClient := newNodeClient(otherNode)

	app := shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}})
	rootCtx, rootCancel := context.WithCancel(t.Context())
	defer rootCancel()
	root := &Runtime{
		ctx:        rootCtx,
		cancel:     rootCancel,
		controller: localClient,
		App:        app,
		busy:       map[string]bool{},
		uncertain:  map[string]protocol.Request{},
		bindings:   map[string]*Runtime{},
	}
	seedTestConsent(root)
	remote := root.newBinding(remoteClient)
	root.bindings[remoteNode.String()] = remote

	tester := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		root.mu.Lock()
		queue := root.queue
		root.queue = nil
		root.mu.Unlock()
		for _, fn := range queue {
			fn(c)
		}
		ui.ToastViewportBase(c, func(ui.Element, []ui.Toast) {})
	}, 1, 1, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	pump := func(runtimes ...*Runtime) {
		root.workers.Wait()
		for _, rt := range runtimes {
			if rt != nil {
				rt.workers.Wait()
			}
		}
		tester.Frame()
	}
	countKind := func(h *telemetryTestHandler, kind string) int {
		h.mu.Lock()
		defer h.mu.Unlock()
		n := 0
		for _, req := range h.requests {
			if req.Command.Kind == kind {
				n++
			}
		}
		return n
	}

	// 1. Unbound runtime with unrelated target cannot register RecentDiagnostic.
	unbound := root.newBinding(unrelatedClient)
	unrelatedHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "unbound failure",
			ReportRef:      localRef,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	_, err := unrelatedClient.Do(t.Context(), protocol.Command{Kind: "read_power_settings"})
	unbound.rememberDiagnostic(err)
	if app.Settings.RecentDiagnostic != nil {
		t.Fatal("unbound runtime with unrelated target should not populate RecentDiagnostic")
	}

	// 2. Active remote binding populates RecentDiagnostic and dispatches to remote Node.
	remoteHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "remote storage failure",
			ReportRef:      remoteRef,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	remote.command(protocol.Command{Kind: "read_power_settings"}, "session_changed", nil)
	pump(remote)
	if app.Settings.RecentDiagnostic == nil {
		t.Fatal("expected active remote binding incident to populate RecentDiagnostic")
	}
	at, staleSend := app.Settings.RecentDiagnostic()
	if at.IsZero() || staleSend == nil {
		t.Fatal("expected active RecentDiagnostic callback for remote binding")
	}
	remoteHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{Kind: "diagnostics_sent"}, nil
	}
	confirmTestConsent(localHandler)
	staleSend()
	pump(remote)
	pump(remote)
	if got := countKind(remoteHandler, "send_diagnostics"); got != 1 {
		t.Fatalf("remote send_diagnostics count = %d, want 1", got)
	}
	if got := countKind(localHandler, "send_diagnostics"); got != 0 {
		t.Fatalf("local send_diagnostics count = %d, want 0", got)
	}

	// 3. Replacing the remote binding for the same target invalidates display and captured send.
	replacement := root.newBinding(replacementClient)
	root.bindings[remoteNode.String()] = replacement
	if shownAt, shownSend := app.Settings.RecentDiagnostic(); !shownAt.IsZero() || shownSend != nil {
		t.Fatalf("replaced binding still exposed RecentDiagnostic (%v, %v)", shownAt, shownSend != nil)
	}
	staleSend()
	pump(remote, replacement)
	if app.Settings.Telemetry.Pending || app.Settings.Busy[settings.BusyDiagnostics] {
		t.Fatalf("stale callback on replaced binding left Pending=%v Busy=%v", app.Settings.Telemetry.Pending, app.Settings.Busy[settings.BusyDiagnostics])
	}
	if got := countKind(remoteHandler, "send_diagnostics"); got != 1 {
		t.Fatalf("replaced binding dispatched unexpected send_diagnostics: %d", got)
	}
	if got := countKind(replacementHandler, "send_diagnostics"); got != 0 {
		t.Fatalf("replacement binding received stale send_diagnostics: %d", got)
	}

	// 4. Closing the owning binding (while its controller stays connected) invalidates
	// both display and captured click callback without leaving Pending/Busy stuck.
	replacementHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeUnavailable,
			Message:        "replacement incident",
			ReportRef:      remoteRef,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	replacement.command(protocol.Command{Kind: "read_power_settings"}, "session_changed", nil)
	pump(replacement)
	_, closedSend := app.Settings.RecentDiagnostic()
	if closedSend == nil {
		t.Fatal("expected replacement binding RecentDiagnostic before Close")
	}
	_ = replacement.Close()
	if shownAt, shownSend := app.Settings.RecentDiagnostic(); !shownAt.IsZero() || shownSend != nil {
		t.Fatalf("closed binding still exposed RecentDiagnostic (%v, %v)", shownAt, shownSend != nil)
	}
	replacementHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{Kind: "diagnostics_sent"}, nil
	}
	closedSend()
	replacement.sendDiagnostics()
	replacement.resetTelemetry()
	replacement.readTelemetry()
	replacement.saveTelemetry()
	pump(replacement)
	if app.Settings.Telemetry.Pending || app.Settings.Busy[settings.BusyDiagnostics] || app.Settings.Busy[settings.BusyTelemetry] {
		t.Fatalf("closed runtime left Pending=%v BusyDiagnostics=%v BusyTelemetry=%v",
			app.Settings.Telemetry.Pending, app.Settings.Busy[settings.BusyDiagnostics], app.Settings.Busy[settings.BusyTelemetry])
	}
	if got := countKind(replacementHandler, "send_diagnostics"); got != 0 {
		t.Fatalf("closed binding dispatched %d send_diagnostics, want 0", got)
	}

	// 5. readTelemetry observing Errors == false clears RecentDiagnostic and disables captured send.
	localHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "local incident",
			ReportRef:      localRef,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	root.command(protocol.Command{Kind: "read_power_settings"}, "session_changed", nil)
	pump()
	_, localSend := app.Settings.RecentDiagnostic()
	if localSend == nil {
		t.Fatal("expected local RecentDiagnostic before readTelemetry")
	}
	localHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{
			Kind: "telemetry_settings",
			Data: protocol.TelemetrySettings{Revision: 4, Errors: false, Metrics: true},
		}, nil
	}
	root.readTelemetry()
	pump()
	if app.Settings.RecentDiagnostic != nil {
		t.Fatal("readTelemetry(Errors: false) did not clear RecentDiagnostic")
	}
	localSend()
	pump()
	if app.Settings.Telemetry.Pending || app.Settings.Busy[settings.BusyDiagnostics] {
		t.Fatalf("captured send after Errors=false left Pending=%v Busy=%v", app.Settings.Telemetry.Pending, app.Settings.Busy[settings.BusyDiagnostics])
	}
	if got := countKind(localHandler, "send_diagnostics"); got != 0 {
		t.Fatalf("captured send after Errors=false dispatched %d send_diagnostics, want 0", got)
	}
}

func TestDeliveredFailureDisplayPathsSelectIncidentDiagnostics(t *testing.T) {
	const (
		createRef  = "22222222-3333-4444-8555-666666666666"
		queueRef   = "33333333-4444-4555-8666-777777777777"
		replayRef  = "44444444-5555-4666-8777-888888888888"
		forwardRef = "55555555-6666-4777-8888-999999999999"
		diagRef    = "66666666-7777-4888-8999-aaaaaaaaaaaa"
	)
	localNode := protocol.NodeID{1}
	remoteNode := protocol.NodeID{2}

	newNodeClient := func(id protocol.NodeID) (*telemetryTestHandler, *client.Client) {
		h := &telemetryTestHandler{
			reply: func(protocol.Request) (protocol.Output, error) {
				return protocol.Output{Kind: "diagnostics_sent"}, nil
			},
		}
		c := client.New(link.NewLocal(id, id, h))
		if err := c.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return h, c
	}

	localHandler, localClient := newNodeClient(localNode)
	remoteHandler, remoteClient := newNodeClient(remoteNode)

	app := shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}})
	root := &Runtime{
		ctx:                   t.Context(),
		controller:            localClient,
		App:                   app,
		busy:                  map[string]bool{},
		uncertain:             map[string]protocol.Request{},
		bindings:              map[string]*Runtime{},
		conversationCreations: map[string]conversationCreation{},
		conversationCreating:  map[string]bool{},
		queuedSends:           map[protocol.SessionID]map[protocol.TurnID]*queuedSend{},
	}
	seedTestConsent(root)
	remote := root.newBinding(remoteClient)
	root.bindings[remoteNode.String()] = remote

	tester := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		root.mu.Lock()
		queue := root.queue
		root.queue = nil
		root.mu.Unlock()
		for _, fn := range queue {
			fn(c)
		}
		ui.ToastViewportBase(c, func(ui.Element, []ui.Toast) {})
	}, 1, 1, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	pump := func() {
		root.workers.Wait()
		remote.workers.Wait()
		tester.Frame()
	}
	lastDiagnosticsRef := func(h *telemetryTestHandler) (string, int) {
		h.mu.Lock()
		defer h.mu.Unlock()
		var last string
		count := 0
		for _, req := range h.requests {
			if req.Command.Kind == "send_diagnostics" {
				count++
				if data, ok := protocol.DataAs[protocol.IncidentDiagnostics](req.Command.Data); ok {
					last = data.ReportRef
				} else {
					last = ""
				}
			}
		}
		return last, count
	}

	// 1. Direct controller.Settle failure in resumeCreation (conversation_create) populates RecentDiagnostic.
	localHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "session creation failed",
			ReportRef:      createRef,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	draftID := "draft/1"
	cv := &viewmodel.Conversation{ID: draftID}
	comp := app.Composer(draftID)
	createReq := localClient.Prepare(protocol.Command{Kind: "create_session", Data: protocol.CommandCreateSessionPayload{}})
	pending := conversationCreation{
		request: createReq,
		actions: &conversationActions{r: root, cv: cv, comp: comp},
	}
	root.conversationCreations[draftID] = pending
	root.resumeCreation(draftID, pending, true, false)
	pump()

	if app.Settings.RecentDiagnostic == nil {
		t.Fatal("resumeCreation Settle incident did not populate RecentDiagnostic")
	}

	// 2. Replay warning (ReportIncident=false), non-incident refusal, and send_diagnostics failure
	// delivered through report/reportKeys/sendDiagnostic must NOT overwrite createRef.
	localHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "replayed failure warning",
			ReportRef:      replayRef,
			ReportOwned:    true,
			ReportIncident: false,
		}
	}
	_, replayErr := localClient.Settle(t.Context(), localClient.Prepare(protocol.Command{Kind: "rename_session"}))
	root.enqueue(func(c *ui.Context) {
		root.report(c, replayErr, "session_changed")
		root.reportKeys(c, replayErr, "chat_action_failed", "session_changed", "chat_action_unknown")
	})
	pump()

	localHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "diagnostics upload failed",
			ReportRef:      diagRef,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	root.sendDiagnostics()
	pump()

	localHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{Kind: "diagnostics_sent"}, nil
	}
	_, send := app.Settings.RecentDiagnostic()
	if send == nil {
		t.Fatal("RecentDiagnostic lost active callback after replay/non-incident/send_diagnostics")
	}
	confirmTestConsent(localHandler)
	send()
	pump()
	pump()
	if gotRef, count := lastDiagnosticsRef(localHandler); count != 2 || gotRef != createRef {
		t.Fatalf("after replay/send_diagnostics, incident ref = %q (count=%d), want %q (count=2)", gotRef, count, createRef)
	}

	// 3. Direct controller.Settle failure in sendQueuedTurn (conversation_queue) updates RecentDiagnostic on its Node.
	remoteHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeUnavailable,
			Message:        "queue dispatch failed",
			ReportRef:      queueRef,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	remote.sendQueuedTurn(protocol.NewSessionID(), 1, protocol.ConversationPending{Turn: protocol.NewTurnID(), Revision: 1})
	pump()
	_, sendQueue := app.Settings.RecentDiagnostic()
	if sendQueue == nil {
		t.Fatal("sendQueuedTurn Settle incident did not populate RecentDiagnostic")
	}
	remoteHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{Kind: "diagnostics_sent"}, nil
	}
	confirmTestConsent(localHandler)
	sendQueue()
	pump()
	pump()
	if gotRef, count := lastDiagnosticsRef(remoteHandler); count != 1 || gotRef != queueRef {
		t.Fatalf("remote queue incident ref = %q (count=%d), want %q (count=1)", gotRef, count, queueRef)
	}

	// 4. Forwarded create_session_at failing on local Node while resumed from remote binding
	// keeps local Node as diagnostic owner.
	localHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{
			Code:           protocol.ErrorCodeInternal,
			Message:        "forward admission failed",
			ReportRef:      forwardRef,
			ReportOwned:    true,
			ReportIncident: true,
		}
	}
	forwardDraft := "draft/forward"
	forwardCV := &viewmodel.Conversation{ID: forwardDraft, Node: remoteNode.String()}
	forwardComp := app.Composer(forwardDraft)
	forwardReq := localClient.Prepare(protocol.Command{
		Kind: "create_session_at",
		Data: protocol.CommandCreateSessionAtPayload{Target: remoteNode},
	})
	forwardPending := conversationCreation{
		request: forwardReq,
		actions: &conversationActions{r: remote, cv: forwardCV, comp: forwardComp},
	}
	remote.conversationCreations[forwardDraft] = forwardPending
	remote.resumeCreation(forwardDraft, forwardPending, true, false)
	pump()

	localHandler.reply = func(protocol.Request) (protocol.Output, error) {
		return protocol.Output{Kind: "diagnostics_sent"}, nil
	}
	_, sendForward := app.Settings.RecentDiagnostic()
	if sendForward == nil {
		t.Fatal("forwarded create_session_at incident did not populate RecentDiagnostic")
	}
	confirmTestConsent(localHandler)
	sendForward()
	pump()
	pump()
	if gotRef, count := lastDiagnosticsRef(localHandler); count != 3 || gotRef != forwardRef {
		t.Fatalf("forwarded creation incident sent to local: ref=%q count=%d, want %q count=3", gotRef, count, forwardRef)
	}
	if _, remoteCount := lastDiagnosticsRef(remoteHandler); remoteCount != 1 {
		t.Fatalf("forwarded creation incident wrongly sent to remote: count=%d, want 1", remoteCount)
	}
	root.initHosts()
	// Silent work must not compete with the last failure shown by the
	// executing Runtime, even when all of the responses carry incident refs.
	localHandler.reply = func(req protocol.Request) (protocol.Output, error) {
		return protocol.Output{}, &protocol.Fault{Code: protocol.ErrorCodeInternal, Message: req.Command.Kind + " unavailable", ReportRef: createRef, ReportOwned: true, ReportIncident: true}
	}
	state := root.hosts[localNode.String()]
	root.readHostInfo(state)
	root.readTraceSettings()
	root.execute(protocol.Command{Kind: "read_power_settings"}, func(*ui.Context, protocol.Output, error) {})
	pump()
	if !strings.Contains(app.Settings.RecentDiagnosticDetail, forwardRef[:8]) {
		t.Fatal("background read displaced the displayed incident")
	}
	action := root.hostActions(localNode.String()).RuntimeErrorShown
	if action == nil {
		t.Fatal("host inspection did not retain the failure for presentation")
	}
	action()
	if !strings.Contains(app.Settings.RecentDiagnosticDetail, "inspect_host unavailable") {
		t.Fatal("presented host error not selected")
	}
	sendForward()
	if app.Settings.Telemetry.Pending {
		t.Fatal("old click selected a replaced incident")
	}
	confirmTestConsent(localHandler)
	// Terminal tabs and metrics live on root, but the resource commands run on remote.
	metricsHost := root.ensureHost(remoteNode.String(), remote, false)
	root.packages = newPackageState()
	root.packages.terminals = map[string]*liveTerminal{}
	worktree := protocol.WorktreeID{1}
	shareFailure := func() {
		root.connections = &connectionState{shareGeneration: 2}
		change, err := root.prepareConnectionShare(t.Context(), protocol.NetworkSelection{Kind: "iroh"}, nil)
		if err == nil {
			t.Fatal("expected network settings failure")
		}
		root.enqueue(func(c *ui.Context) {
			root.reportShareFailure(c, 1, change, err)
			if app.Settings.RecentDiagnostic != nil {
				t.Error("superseded share selected an incident")
			}
			root.reportShareFailure(c, 2, change, err)
		})
	}
	for _, tc := range []struct {
		kind    string
		handler *telemetryTestHandler
		run     func()
	}{
		{"create_terminal", remoteHandler, func() {
			if _, ok := root.createLiveTerminal(remote, worktree, terminalPanel); !ok {
				t.Fatal("terminal was not dispatched")
			}
		}},
		{"close_terminal", remoteHandler, func() {
			root.closeTerminalCommand(remote, "fixture", protocol.Command{Kind: "close_terminal", Data: protocol.CommandCloseTerminalPayload{Worktree: worktree, Terminal: protocol.TerminalID{1}}}, nil)
		}},
		{"read_host_metrics", remoteHandler, func() { root.readHostMetrics(metricsHost, true) }},
		{"read_power_settings", localHandler, root.readPower},
		{"read_telemetry_settings", localHandler, root.readTelemetry},
		{"read_terminal_settings", localHandler, root.readTerminalSettings},
		{"read_network_settings", localHandler, shareFailure},
		{"save_network_settings", localHandler, shareFailure},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			root.clearRecentDiagnostic()
			other := remoteHandler
			if tc.handler == remoteHandler {
				other = localHandler
			}
			_, before := lastDiagnosticsRef(tc.handler)
			_, otherBefore := lastDiagnosticsRef(other)
			tc.handler.reply = func(req protocol.Request) (protocol.Output, error) {
				if req.Command.Kind == "send_diagnostics" {
					return protocol.Output{Kind: "diagnostics_sent"}, nil
				}
				if tc.kind == "save_network_settings" && req.Command.Kind == "read_network_settings" {
					return protocol.Output{Kind: "network_settings", Data: protocol.NetworkSettings{Revision: 1}}, nil
				}
				if req.Command.Kind != tc.kind {
					t.Errorf("unexpected command %s", req.Command.Kind)
				}
				code := protocol.ErrorCodeInternal
				if tc.kind == "read_network_settings" {
					code = protocol.ErrorCodeUnavailable
				}
				return protocol.Output{}, &protocol.Fault{Code: code, Message: "storage failure", ReportRef: createRef, ReportOwned: true, ReportIncident: true}
			}
			tc.run()
			pump()
			if app.Settings.RecentDiagnostic == nil {
				t.Fatal("displayed failure did not select the incident")
			}
			at, send := app.Settings.RecentDiagnostic()
			if !strings.Contains(app.Settings.RecentDiagnosticDetail, createRef[:8]) || !strings.Contains(app.Settings.RecentDiagnosticDetail, "storage failure") {
				t.Fatalf("missing incident detail %q", app.Settings.RecentDiagnosticDetail)
			}
			if at.IsZero() || send == nil {
				t.Fatal("displayed failure did not offer diagnostics")
			}
			confirmTestConsent(localHandler)
			send()
			pump()
			pump()
			if ref, n := lastDiagnosticsRef(tc.handler); n != before+1 || ref != createRef {
				t.Fatalf("executing Node got %d sends (was %d), ref=%q", n, before, ref)
			}
			if _, n := lastDiagnosticsRef(other); n != otherBefore {
				t.Fatal("other Node received the incident")
			}
		})
	}
}

func TestTelemetryConsentAcrossWindows(t *testing.T) {
	t.Setenv("SAILRY_TELEMETRY", "off")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	host, err := node.StartWithOptions(ctx, filepath.Join(t.TempDir(), "profile"), node.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Stop(context.Background())
	controller := client.New(link.NewLocal(host.ID(), host.ID(), host))
	if err := controller.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	changed := make(chan struct{}, 1)
	defer controller.OnChange(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})()
	newWindow := func() *Runtime {
		return &Runtime{ctx: ctx, controller: controller, App: shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}}),
			bindings: map[string]*Runtime{}, busy: map[string]bool{}, uncertain: map[string]protocol.Request{}}
	}
	a, b := newWindow(), newWindow()
	// Both windows share the real local consent stream. The displayed failure
	// comes from a different Node, so local revocation must guard that send too.
	id := protocol.NodeID{2}
	handler := &telemetryTestHandler{reply: func(req protocol.Request) (protocol.Output, error) {
		if req.Command.Kind == "send_diagnostics" {
			t.Error("stale action dispatched diagnostics")
			return protocol.Output{Kind: "diagnostics_sent"}, nil
		}
		return protocol.Output{}, &protocol.Fault{Code: protocol.ErrorCodeInternal, Message: "remote incident", ReportRef: "11111111-2222-4333-8444-555555555555", ReportOwned: true, ReportIncident: true}
	}}
	remoteClient := client.New(link.NewLocal(id, id, handler))
	if err := remoteClient.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer remoteClient.Close()
	remote := a.newBinding(remoteClient)
	a.bindings[id.String()] = remote
	tester := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		for _, r := range []*Runtime{a, b} {
			r.mu.Lock()
			queue := r.queue
			r.queue = nil
			r.mu.Unlock()
			for _, fn := range queue {
				fn(c)
			}
		}
		ui.ToastViewportBase(c, func(ui.Element, []ui.Toast) {})
	}, 1, 1, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	pump := func() {
		a.workers.Wait()
		b.workers.Wait()
		remote.workers.Wait()
		tester.Frame()
	}
	a.readTelemetry()
	b.readTelemetry()
	pump()
	ma, mb := &a.App.Settings.Telemetry, &b.App.Settings.Telemetry
	if !ma.Saved.Errors || ma.Saved.InstallationID == [16]byte{} || ma.Saved != mb.Saved {
		t.Fatal("missing shared initial consent")
	}
	waitRevision := func(revision uint64) {
		t.Helper()
		for controller.TelemetrySettingsRevision() < revision {
			select {
			case <-changed:
			case <-ctx.Done():
				t.Fatal("consent event did not arrive")
			}
		}
	}
	for _, reset := range []bool{true, false} {
		remote.command(protocol.Command{Kind: "read_power_settings"}, "session_changed", nil)
		pump()
		show := a.App.Settings.RecentDiagnostic
		if show == nil {
			t.Fatal("missing incident")
		}
		_, send := show()
		if send == nil {
			t.Fatal("missing incident action")
		}
		old := ma.Saved.InstallationID
		if reset {
			b.resetTelemetry()
			pump()
		} else {
			// Window A misses the intermediate disabled state.
			for _, enabled := range []bool{false, true} {
				mb.Draft.Errors = enabled
				b.saveTelemetry()
				pump()
				if mb.Saved.Errors != enabled {
					t.Fatal("save did not apply")
				}
			}
		}
		if (mb.Saved.InstallationID != old) != reset || mb.Revision <= ma.Revision {
			t.Fatal("wrong identity or consent generation")
		}
		waitRevision(mb.Revision)
		checkStale := func() {
			t.Helper()
			if at, action := show(); !at.IsZero() || action != nil {
				t.Fatal("previous selection revived")
			}
			send()
			pump()
			if ma.Pending || a.App.Settings.Busy[settings.BusyDiagnostics] {
				t.Fatal("stale action left diagnostics busy")
			}
		}
		checkStale()
		a.readTelemetry()
		pump()
		if ma.Saved != mb.Saved || ma.Revision != mb.Revision || a.App.Settings.RecentDiagnostic != nil {
			t.Fatal("window did not adopt new consent")
		}
		checkStale()
	}

	// A's Metrics-only edit conflicts with B's revocation. The automatic
	// refresh must keep that edit without treating Errors as edited too.
	metrics := !ma.Saved.Metrics
	ma.Draft.Metrics = metrics
	mb.Draft.Errors = false
	b.saveTelemetry()
	pump()
	if mb.Saved.Errors || mb.Revision <= ma.Revision {
		t.Fatal("window B did not revoke consent")
	}
	a.saveTelemetry()
	pump()
	if ma.Pending || ma.Revision >= mb.Revision || ma.Draft.Metrics != metrics {
		t.Fatal("conflicting save did not retain window A's draft")
	}
	waitRevision(mb.Revision)
	a.followTelemetry()
	pump()
	if ma.Revision != mb.Revision || ma.Saved != mb.Saved || ma.Draft.Errors || ma.Draft.Metrics != metrics {
		t.Fatalf("refresh mixed consent with a Metrics edit: %+v", ma)
	}
	a.saveTelemetry()
	pump()
	b.readTelemetry()
	pump()
	if ma.Revision != mb.Revision || ma.Saved != mb.Saved || mb.Saved.Errors || mb.Saved.Metrics != metrics {
		t.Fatalf("retry lost Metrics or restored revoked consent: %+v", mb)
	}

	// A explicitly enables Errors. The save completes, but a later
	// revocation reaches the stream before A processes its success reply.
	ma.Draft.Errors = true
	a.saveTelemetry()
	a.workers.Wait()
	revoke := protocol.TelemetryUpdate{Revision: ma.Revision + 1, Errors: false, Metrics: metrics}
	if _, err := controller.Do(ctx, protocol.Command{Kind: "save_telemetry_settings", Data: revoke}); err != nil {
		t.Fatal(err)
	}
	waitRevision(revoke.Revision + 1)
	pump()
	a.followTelemetry()
	pump()
	if ma.Revision != revoke.Revision+1 || ma.Saved.Errors || ma.Draft != ma.Saved {
		t.Fatalf("completed edit survived a newer revocation: %+v", ma)
	}
}

func TestIncidentInvalidatedByRecoveryAndAuthoritativeConsent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	id := protocol.NodeID{1}
	consent := protocol.TelemetrySettings{Errors: true, InstallationID: [16]byte{1}, Revision: 1}
	reads := 0
	handler := &telemetryTestHandler{reply: func(req protocol.Request) (protocol.Output, error) {
		switch req.Command.Kind {
		case "read_telemetry_settings":
			reads++
			return protocol.Output{Kind: "telemetry_settings", Data: consent}, nil
		case "send_diagnostics":
			t.Error("sent a stale incident")
			return protocol.Output{Kind: "diagnostics_sent"}, nil
		}
		return protocol.Output{}, &protocol.Fault{Code: protocol.ErrorCodeInternal, ReportOwned: true, ReportIncident: true, Message: "fixture failed", ReportRef: "11111111-2222-4333-8444-555555555555"}
	}}
	controller := client.New(link.NewLocal(id, id, handler))
	if err := controller.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	r := &Runtime{controller: controller, ctx: ctx, App: shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}}), busy: map[string]bool{}, uncertain: map[string]protocol.Request{}}
	tester := ui.NewTesterWith(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		r.mu.Lock()
		queue := r.queue
		r.queue = nil
		r.mu.Unlock()
		for _, fn := range queue {
			fn(c)
		}
		ui.ToastViewportBase(c, func(ui.Element, []ui.Toast) {})
	}, 1, 1, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	pump := func() { r.workers.Wait(); tester.Frame() }
	r.readTelemetry()
	pump()
	m := r.App.Settings
	selectIncident := func() func() {
		t.Helper()
		r.command(protocol.Command{Kind: "read_power_settings"}, "session_changed", nil)
		pump()
		if m.RecentDiagnostic == nil {
			t.Fatal("missing incident after consent read")
		}
		_, send := m.RecentDiagnostic()
		if send == nil {
			t.Fatal("missing incident action")
		}
		return send
	}
	for _, kind := range []string{"snapshot", "reconnect", "target"} {
		send := selectIncident()
		show := m.RecentDiagnostic
		prior := reads
		switch kind {
		case "snapshot":
			// Both consent changes have already been subsumed by the snapshot;
			// there is no telemetry_settings_changed event for this observation.
			consent.Revision += 2
			changed := make(chan struct{}, 1)
			unsubscribe := controller.OnChange(func() {
				select {
				case changed <- struct{}{}:
				default:
				}
			})
			before, _ := controller.TelemetryObservation()
			handler.mu.Lock()
			handler.subscription.updates <- protocol.Update{Kind: "reset_required"}
			handler.mu.Unlock()
			for {
				after, _ := controller.TelemetryObservation()
				if after != 0 && after != before {
					break
				}
				select {
				case <-changed:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			unsubscribe()
		case "reconnect":
			if err := controller.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
		case "target":
			r.showNodeSettings(nil)
		}
		if _, action := show(); action != nil {
			t.Fatalf("%s kept stale action", kind)
		}
		send()
		r.followTelemetry()
		pump()
		if reads != prior+1 || m.Telemetry.Revision != consent.Revision || m.Telemetry.Pending || m.RecentDiagnostic != nil {
			t.Fatalf("%s did not refresh consent once: reads %d to %d; settings %+v", kind, prior, reads, m.Telemetry)
		}
		send()
		if m.Telemetry.Pending {
			t.Fatalf("%s revived previous action", kind)
		}
	}
	// The local consent read must catch changes not yet observed. Even an
	// equal revision cannot substitute a different installation.
	send := selectIncident()
	consent.InstallationID[0]++
	send()
	pump()
	pump()
	if m.Telemetry.Pending || m.Busy[settings.BusyDiagnostics] || m.RecentDiagnostic != nil || m.Telemetry.Saved.InstallationID != consent.InstallationID {
		t.Fatal("local authority did not invalidate the stale action")
	}
}
