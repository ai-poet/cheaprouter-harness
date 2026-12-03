package link

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/link/iroh"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestWatchConnectionBacksOffFailedDials(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		link := newFixtureLink(t)
		peer := protocol.NodeID{9}
		link.trusted[peer] = true
		link.endpoint = &iroh.Endpoint{}
		slot, err := link.slot(t.Context(), peer)
		if err != nil {
			t.Fatal(err)
		}
		slot.telemetry = &connectionTelemetry{changed: make(chan struct{}), cancel: func() {}}
		slot.telemetry.close()
		link.releaseSlot(slot)

		start := time.Now()
		var attempts []time.Duration
		link.timeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			// Fail Connect before entering the native library.
			attempts = append(attempts, time.Since(start))
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			return ctx, cancel
		}
		updates, stop := watchFixtureConnection(t, link.Remote(EndpointAddress{ID: peer}))
		requireConnectionRoute(t, updates, "")
		time.Sleep(23 * time.Second)
		synctest.Wait()
		want := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 15 * time.Second, 23 * time.Second}
		if !slices.Equal(attempts, want) {
			t.Fatalf("dial attempts = %v, want %v", attempts, want)
		}
		stop()
		requireNoConnectionUpdate(t, updates)
	})
}

func TestWatchConnectionWakesForPublishedTelemetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		link := newFixtureLink(t)
		peer := protocol.NodeID{9}
		remote := link.Remote(EndpointAddress{ID: peer})
		updates, stop := watchFixtureConnection(t, remote)
		requireConnectionRoute(t, updates, "")
		// No slot: the watch must remain disconnected, even when backed off.
		time.Sleep(8 * time.Second)
		synctest.Wait()
		requireNoConnectionUpdate(t, updates)

		ctx, cancel := context.WithCancel(link.ctx)
		defer cancel()
		// An empty dial permit means another caller still owns the dial.
		slot := &outgoingSlot{ctx: ctx, cancel: cancel, dial: make(chan struct{}, 1)}
		route := RouteP2P
		state := &connectionTelemetry{value: ConnectionInfo{Route: &route}, changed: make(chan struct{}), cancel: func() {}}
		slot.telemetry = state
		link.mu.Lock()
		link.trusted[peer], link.outgoing[peer] = true, slot
		link.mu.Unlock()
		link.notifyConnChanged()
		synctest.Wait()
		requireConnectionRoute(t, updates, RouteP2P)

		// A replacement can be published while the dial is still held. Closing
		// the observed state must reread the slot without waiting for a timer.
		relay := RouteRelay
		replacement := &connectionTelemetry{value: ConnectionInfo{Route: &relay}, changed: make(chan struct{}), cancel: func() {}}
		slot.mu.Lock()
		slot.telemetry = replacement
		slot.mu.Unlock()
		state.close()
		synctest.Wait()
		requireConnectionRoute(t, updates, "")
		requireConnectionRoute(t, updates, RouteRelay)
		stop()
		requireConnectionRoute(t, updates, "")
		requireNoConnectionUpdate(t, updates)
	})
}

func watchFixtureConnection(t *testing.T, remote *Remote) (<-chan ConnectionInfo, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	updates := make(chan ConnectionInfo, 8)
	done := make(chan error, 1)
	go func() {
		done <- remote.WatchConnection(ctx, func(info ConnectionInfo) { updates <- info })
	}()
	synctest.Wait()
	return updates, func() {
		t.Helper()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("watch returned %v, want cancellation", err)
		}
	}
}

func requireConnectionRoute(t *testing.T, updates <-chan ConnectionInfo, want Route) {
	t.Helper()
	select {
	case info := <-updates:
		if want == "" && (info.Route != nil || info.RTTMS != nil) ||
			want != "" && (info.Route == nil || *info.Route != want) {
			t.Fatalf("connection info = %+v, want route %q", info, want)
		}
	default:
		t.Fatalf("missing connection update for route %q", want)
	}
}

func requireNoConnectionUpdate(t *testing.T, updates <-chan ConnectionInfo) {
	t.Helper()
	select {
	case info := <-updates:
		t.Fatalf("unexpected connection update: %+v", info)
	default:
	}
}
