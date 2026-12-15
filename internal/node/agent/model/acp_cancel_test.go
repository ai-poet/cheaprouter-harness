package model

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/program"
	acp "github.com/coder/acp-go-sdk"
)

type delayedPromptBlock struct {
	entered, resume chan struct{}
}

func (block delayedPromptBlock) MarshalJSON() ([]byte, error) {
	close(block.entered)
	<-block.resume
	return json.Marshal(map[string]string{"type": "text", "text": strings.Repeat("x", 2<<20)})
}

func TestACPCancelDuringPromptMarshal(t *testing.T) {
	for _, test := range []struct {
		name   string
		freeze bool
		settle time.Duration
	}{
		{"delivered in order", false, 5 * time.Second},
		{"blocked prompt fails both leases", true, 500 * time.Millisecond},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := acpFixtureModel(t, "meta", []acpFixtureReply{
				{Chunks: []string{"accepted"}, FreezeStdin: test.freeze}, {Hang: true},
			}, func(capture *ACPCapture) { capture.Adapter.Acp.Concurrency = 2 })
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			entry, agent, err := fixture.model.lease(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			defer fixture.model.capture.Pool.Release(entry, false)
			other, peer, err := fixture.model.lease(ctx, false)
			if err != nil || peer != agent {
				t.Fatalf("leases did not share the connection: %v", err)
			}
			defer fixture.model.capture.Pool.Release(other, false)

			block := delayedPromptBlock{make(chan struct{}), make(chan struct{})}
			resume := sync.OnceFunc(func() { close(block.resume) })
			defer resume()
			done := agent.startPrompt(ctx, "slow", []any{block})
			select {
			case <-block.entered:
			case <-ctx.Done():
				t.Fatal("prompt serialization did not start")
			}
			// A successful write by the other lease must not release slow's
			// cancel. The fixture can also stop reading after that write.
			accepted := make(chan struct{})
			peer.mu.Lock()
			peer.sinks["peer"] = func(bool, string) { close(accepted) }
			peer.mu.Unlock()
			peerDone := peer.startPrompt(ctx, "peer", []any{})
			select {
			case <-accepted:
			case <-ctx.Done():
				t.Fatal("peer prompt was not delivered")
			}
			// Resume marshaling only after cancellation has started.
			wake := make(chan struct{}, 1)
			wake <- struct{}{}
			keep := acpCancel(agent, "slow", test.settle, done, wake, resume)
			if keep == test.freeze {
				t.Fatalf("keep = %t with frozen stdin = %t", keep, test.freeze)
			}
			select {
			case result := <-peerDone:
				if (result.err != nil) != test.freeze || ctx.Err() != nil {
					t.Fatalf("peer result = %+v, context = %v", result, ctx.Err())
				}
			case <-ctx.Done():
				t.Fatal("peer request remained pending")
			}
			if test.freeze {
				select {
				case <-agent.process.Done():
				default:
					t.Fatal("blocked prompt kept the shared process alive")
				}
				return
			}
			var methods []string
			for _, line := range fixture.received("") {
				if params, ok := line["params"].(map[string]any); ok && params["sessionId"] == "slow" {
					methods = append(methods, line["method"].(string))
				}
			}
			if strings.Join(methods, ",") != "session/prompt,session/cancel" {
				t.Fatalf("slow session delivery = %v", methods)
			}
		})
	}
}

func TestACPSilentSessionRetiresAfterOtherLease(t *testing.T) {
	t.Parallel()
	fixture := acpFixtureModel(t, "meta,ignore-cancel", []acpFixtureReply{{Hang: true}}, func(capture *ACPCapture) {
		capture.Adapter.Acp.Concurrency = 2
		capture.stall, capture.settle = 100*time.Millisecond, 100*time.Millisecond
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entry, agent, err := fixture.model.lease(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	session, err := acpCall[acpSession](ctx, agent, acp.AgentMethodSessionNew, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	stalled := fixture.run(ctx, acpRequest(t, "", acpUser), nil)
	if stalled.failure == nil || !stalled.failure.StreamStalled() || len(fixture.received("session/cancel")) != 1 || len(fixture.received("initialize")) != 1 {
		t.Fatalf("expected one cancelled prompt on the shared connection: %+v", stalled)
	}
	// The other lease was already active and can still use its session.
	reply, err := acpCall[acpPrompted](ctx, agent, acp.AgentMethodSessionPrompt, map[string]any{"sessionId": session.SessionID})
	if err != nil || reply.StopReason != "end_turn" {
		t.Fatalf("the shared lease failed: %+v, %v", reply, err)
	}
	fixture.model.capture.Pool.Release(entry, true)
	select {
	case <-agent.process.Done():
	case <-ctx.Done():
		t.Fatal("the retired process outlived its final lease")
	}
}

type observedCancelWriter struct {
	io.Writer
	prompt, entered, returned chan struct{}
}

func (w *observedCancelWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("session/cancel")) {
		close(w.entered)
		defer close(w.returned)
	} else {
		defer close(w.prompt)
	}
	return w.Writer.Write(p)
}

func TestACPCancelPromptDoneBeforeBlockedWrite(t *testing.T) {
	t.Parallel()
	fixture := acpFixtureModel(t, "meta", []acpFixtureReply{{FreezeStdin: true}}, nil)
	spec, _ := fixture.model.launch(false)
	process, err := program.Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer process.Kill()
	writer := &observedCancelWriter{process.Stdin, make(chan struct{}), make(chan struct{}), make(chan struct{})}
	agent := &acpAgent{process: process, conn: acp.NewConnection(nil, writer, process.Stdout)}
	// A second request is waiting on the same connection. The agent stops
	// reading stdin after that prompt; the large cancel cannot fit in the pipe.
	peer := make(chan error, 1)
	go func() {
		_, err := acp.SendRequest[acpPrompted](agent.conn, t.Context(), acp.AgentMethodSessionPrompt, map[string]any{"sessionId": "other"})
		peer <- err
	}()
	deadline := time.After(5 * time.Second)
	select {
	case <-writer.prompt:
	case <-deadline:
		t.Fatal("prompt was not sent")
	}
	done, result := make(chan struct{}), make(chan bool, 1)
	go func() {
		result <- acpCancel(agent, strings.Repeat("s", 4<<20), 500*time.Millisecond, done, nil, func() {})
	}()
	select {
	case <-writer.entered:
		close(done)
	case <-deadline:
		t.Fatal("cancel write did not start")
	}
	select {
	case kept := <-result:
		if kept {
			t.Fatal("prompt completion masked a blocked cancel")
		}
	case <-deadline:
		t.Fatal("blocked cancel did not retire the connection")
	}
	select {
	case <-writer.returned:
	default:
		t.Fatal("the SDK write was still blocked after cancellation")
	}
	select {
	case err := <-peer:
		if err == nil {
			t.Fatal("a pending request succeeded on the failed connection")
		}
	case <-deadline:
		t.Fatal("a pending request hung on the failed connection")
	}
}
