//go:build integration

package link

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/link/iroh"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestWatchConnectionReconnectsOverLoopback(t *testing.T) {
	if err := iroh.LoadDefault(true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	bind := func() *Link {
		t.Helper()
		identity, err := OpenIdentity(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		endpoint, err := Bind(ctx, EndpointOptions{
			Identity: identity, Scope: NetworkScope{Bind: "127.0.0.1:0"},
			Peers: &fixturePeerStore{trusted: map[protocol.NodeID]bool{}, addresses: map[protocol.NodeID]EndpointAddress{}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = endpoint.Close() })
		return endpoint
	}
	host, desktop := bind(), bind()
	invitation, err := host.Invite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer invitation.Close()
	address, err := desktop.Pair(ctx, invitation.Ticket())
	if err != nil {
		t.Fatal(err)
	}

	watching, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	updates := make(chan ConnectionInfo, 16)
	go func() {
		done <- desktop.Remote(address).WatchConnection(watching, func(info ConnectionInfo) {
			select {
			case updates <- info:
			case <-watching.Done():
			}
		})
	}()
	t.Cleanup(func() {
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("WatchConnection returned %v", err)
		}
	})
	awaitRoute := func(want Route) {
		t.Helper()
		for {
			select {
			case info := <-updates:
				if want == "" && info.Route == nil || info.Route != nil && *info.Route == want {
					return
				}
			case <-watching.Done():
				t.Fatalf("waiting for route %q: %v", want, watching.Err())
			}
		}
	}
	readSlot := func() (*iroh.Connection, *connectionTelemetry) {
		t.Helper()
		desktop.mu.RLock()
		slot := desktop.outgoing[address.ID]
		desktop.mu.RUnlock()
		if slot == nil {
			t.Fatal("connected without an outgoing slot")
		}
		slot.mu.Lock()
		defer slot.mu.Unlock()
		return slot.connection, slot.telemetry
	}

	awaitRoute("")
	awaitRoute(RouteP2P)
	original, initialTelemetry := readSlot()
	initialTelemetry.close()
	awaitRoute("")
	awaitRoute(RouteP2P)
	cached, refreshed := readSlot()
	if cached != original || refreshed == initialTelemetry {
		t.Fatal("expected new telemetry on the same open connection")
	}

	if err := original.Close(0, "force reconnect"); err != nil {
		t.Fatal(err)
	}
	awaitRoute("")
	awaitRoute(RouteP2P)
	reconnected, _ := readSlot()
	if reconnected == original {
		t.Fatal("expected a new direct connection after the transport closed")
	}
}
