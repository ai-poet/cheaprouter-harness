package live

import (
	"context"
	"sync"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

type telemetryTestHandler struct {
	link.Handler
	mu       sync.Mutex
	requests []protocol.Request
	reply    func(protocol.Request) (protocol.Output, error)
}

func (h *telemetryTestHandler) Subscribe(_ context.Context, node protocol.NodeID, topic protocol.Topic) (link.Subscription, error) {
	s := &conversationTestSubscription{updates: make(chan protocol.Update, 2), closed: make(chan struct{})}
	if topic.Kind == "node" {
		snap := protocol.DefaultSnapshot()
		snap.Node = node
		s.updates <- protocol.Update{Kind: "snapshot", Data: snap}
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

func TestTelemetryIncidentDiagnosticsFlow(t *testing.T) {
	const ref = "e11525db-c4b2-45ff-9b82-ff23c41f1b15"
	node := protocol.NodeID{1}
	handler := &telemetryTestHandler{}
	controller := client.New(link.NewLocal(node, node, handler))
	t.Cleanup(func() { _ = controller.Close() })

	app := shell.NewLive(&viewmodel.Data{Workspace: &viewmodel.Workspace{}})
	app.Settings.Telemetry = settings.Stored[settings.Telemetry]{
		Saved:    settings.Telemetry{Errors: true},
		Draft:    settings.Telemetry{Errors: true},
		Revision: 1,
	}
	r := &Runtime{
		ctx:        t.Context(),
		controller: controller,
		App:        app,
		busy:       map[string]bool{},
		uncertain:  map[string]protocol.Request{},
	}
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
	r.execute(protocol.Command{Kind: "read_telemetry_settings"}, func(*ui.Context, protocol.Output, error) {})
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
	r.execute(protocol.Command{Kind: "read_telemetry_settings"}, func(*ui.Context, protocol.Output, error) {})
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
	send()
	pump()

	// Ordinary sendDiagnostics still sends nil Data.
	r.sendDiagnostics()
	pump()

	handler.mu.Lock()
	if len(handler.requests) != 4 {
		t.Fatalf("dispatched %d requests, want 4", len(handler.requests))
	}
	incidentCmd := handler.requests[2].Command
	plainCmd := handler.requests[3].Command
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
			Data: protocol.TelemetrySettings{Revision: 2, Errors: true},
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
	r.execute(protocol.Command{Kind: "read_telemetry_settings"}, func(*ui.Context, protocol.Output, error) {})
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
	app.Settings.Telemetry = settings.Stored[settings.Telemetry]{
		Saved:    settings.Telemetry{Errors: true},
		Draft:    settings.Telemetry{Errors: true},
		Revision: 1,
	}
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
	remote.execute(protocol.Command{Kind: "read_power_settings"}, func(*ui.Context, protocol.Output, error) {})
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
	staleSend()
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
	replacement.execute(protocol.Command{Kind: "read_power_settings"}, func(*ui.Context, protocol.Output, error) {})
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
	root.execute(protocol.Command{Kind: "read_power_settings"}, func(*ui.Context, protocol.Output, error) {})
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
	app.Settings.Telemetry = settings.Stored[settings.Telemetry]{
		Saved:    settings.Telemetry{Errors: true},
		Draft:    settings.Telemetry{Errors: true},
		Revision: 1,
	}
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
	send()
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
	sendQueue()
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
	sendForward()
	pump()
	if gotRef, count := lastDiagnosticsRef(localHandler); count != 3 || gotRef != forwardRef {
		t.Fatalf("forwarded creation incident sent to local: ref=%q count=%d, want %q count=3", gotRef, count, forwardRef)
	}
	if _, remoteCount := lastDiagnosticsRef(remoteHandler); remoteCount != 1 {
		t.Fatalf("forwarded creation incident wrongly sent to remote: count=%d, want 1", remoteCount)
	}
}
