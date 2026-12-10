package link

import (
	"context"
	"sync"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/link/iroh"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type connectionTelemetry struct {
	mu      sync.Mutex
	value   ConnectionInfo
	changed chan struct{}
	closed  bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func connectionTicks() (<-chan time.Time, func()) {
	ticker := time.NewTicker(time.Second)
	return ticker.C, ticker.Stop
}

func newConnectionTelemetry(ctx context.Context, initial ConnectionInfo, sample func(context.Context) (iroh.ConnectionInfo, error), waitPath func(context.Context) error, ticks func() (<-chan time.Time, func())) *connectionTelemetry {
	lifetime, cancel := context.WithCancel(ctx)
	state := &connectionTelemetry{
		value: copyConnectionInfo(initial), changed: make(chan struct{}), done: make(chan struct{}), cancel: cancel,
	}
	go func() {
		defer close(state.done)
		defer state.close()
		pathChanges := make(chan struct{}, 1)
		if waitPath != nil {
			pathDone := make(chan struct{})
			go func() {
				defer close(pathDone)
				for lifetime.Err() == nil {
					err := waitPath(lifetime)
					select {
					case pathChanges <- struct{}{}:
					case <-lifetime.Done():
						return
					}
					if err != nil {
						return
					}
				}
			}()
			defer func() {
				cancel()
				<-pathDone
			}()
		}
		ticks, stop := ticks()
		defer stop()
		for {
			select {
			case <-lifetime.Done():
				return
			case <-ticks:
			case <-pathChanges:
			}
			info, err := sample(lifetime)
			if err != nil || info.Closed != nil {
				return
			}
			next := selectedConnectionInfo(info)
			next.SmartApproval = initial.SmartApproval
			state.publish(next)
		}
	}()
	return state
}

func selectedConnectionInfo(info iroh.ConnectionInfo) ConnectionInfo {
	if info.Closed != nil || info.Route != "p2p" && info.Route != "relay" {
		return ConnectionInfo{}
	}
	route := Route(info.Route)
	return copyConnectionInfo(ConnectionInfo{Route: &route, RTTMS: info.RTTMS})
}

func (state *connectionTelemetry) publish(value ConnectionInfo) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.closed && !equalConnectionInfo(state.value, value) {
		state.value = copyConnectionInfo(value)
		close(state.changed)
		state.changed = make(chan struct{})
	}
}

func (state *connectionTelemetry) snapshot() (ConnectionInfo, <-chan struct{}, bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	return copyConnectionInfo(state.value), state.changed, state.closed
}

func (state *connectionTelemetry) close() {
	state.cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.closed {
		state.closed = true
		state.value = ConnectionInfo{}
		close(state.changed)
	}
}

func (state *connectionTelemetry) isClosed() bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.closed
}

func (link *Link) newSlotTelemetry(slot *outgoingSlot, connection *iroh.Connection, info iroh.ConnectionInfo, smartApproval bool) *connectionTelemetry {
	ticks := link.ticks
	if ticks == nil {
		ticks = connectionTicks
	}
	initial := selectedConnectionInfo(info)
	initial.SmartApproval = smartApproval
	return newConnectionTelemetry(slot.ctx, initial, connection.Info, connection.WaitPath, ticks)
}

// A failed sample retires the sampler, not necessarily the connection. Reuse
// the fresh native info when recovery confirms the cached connection is open.
func (link *Link) refreshConnectionTelemetry(slot *outgoingSlot, connection *iroh.Connection, info iroh.ConnectionInfo) {
	slot.mu.Lock()
	previous := slot.telemetry
	if slot.connection != connection || slot.ctx.Err() != nil || previous != nil && !previous.isClosed() {
		slot.mu.Unlock()
		return
	}
	slot.telemetry = link.newSlotTelemetry(slot, connection, info, slot.info.SmartApproval)
	slot.mu.Unlock()
	link.notifyConnChanged()
	if previous != nil {
		<-previous.done
	}
}

// Capture the publication signal before inspecting the slot so an update
// between the lookup and the wait cannot be missed.
func (link *Link) connectionStatus(peer protocol.NodeID) (*connectionTelemetry, bool, <-chan struct{}) {
	link.mu.Lock()
	defer link.mu.Unlock()
	if link.connChanged == nil {
		link.connChanged = make(chan struct{})
	}
	slot := link.outgoing[peer]
	if slot == nil || !link.trusted[peer] {
		return nil, false, link.connChanged
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if state := slot.telemetry; state != nil && !state.isClosed() {
		return state, false, link.connChanged
	}
	// If another caller holds the dial permit, wait for publication rather
	// than blocking on the permit after that caller has installed telemetry.
	return nil, len(slot.dial) == 0, link.connChanged
}

func (link *Link) notifyConnChanged() {
	link.mu.Lock()
	defer link.mu.Unlock()
	if link.connChanged != nil {
		close(link.connChanged)
		link.connChanged = make(chan struct{})
	}
}

func (remote *Remote) WatchConnection(ctx context.Context, callback func(ConnectionInfo)) error {
	if callback == nil {
		return invalidLink("connection observer callback is required")
	}
	last := ConnectionInfo{}
	callback(last)
	deliver := func(value ConnectionInfo) {
		if !equalConnectionInfo(last, value) {
			last = copyConnectionInfo(value)
			callback(copyConnectionInfo(value))
		}
	}
	defer func() { deliver(ConnectionInfo{}) }()
	link := remote.link
	scoped, cancel := link.operation(ctx, false)
	defer cancel()
	delay := time.Second
	for {
		if scoped.Err() != nil {
			return scoped.Err()
		}
		state, dialing, published := link.connectionStatus(remote.address.ID)
		if state == nil && !dialing {
			if _, _, err := link.connection(scoped, remote.address, false); err == nil {
				// Consume the signal for our own publication. A successful dial
				// with no live telemetry is not a successful observation.
				state, _, published = link.connectionStatus(remote.address.ID)
			}
		}
		if state != nil {
			for {
				value, changed, closed := state.snapshot()
				if closed {
					break
				}
				delay = time.Second
				deliver(value)
				select {
				case <-scoped.Done():
					return scoped.Err()
				case <-changed:
				}
			}
			deliver(ConnectionInfo{})
			continue
		}
		deliver(ConnectionInfo{})
		wait := time.Second
		if !dialing {
			wait = delay
			delay = min(delay*2, 8*time.Second)
		}
		retry := time.NewTimer(wait)
		select {
		case <-scoped.Done():
			retry.Stop()
			return scoped.Err()
		case <-published:
			retry.Stop()
			delay = time.Second
		case <-retry.C:
		}
	}
}

func equalConnectionInfo(first, second ConnectionInfo) bool {
	if first.Route == nil != (second.Route == nil) || first.RTTMS == nil != (second.RTTMS == nil) || first.SmartApproval != second.SmartApproval {
		return false
	}
	return (first.Route == nil || *first.Route == *second.Route) && (first.RTTMS == nil || *first.RTTMS == *second.RTTMS)
}

func copyConnectionInfo(value ConnectionInfo) ConnectionInfo {
	if value.Route != nil {
		route := *value.Route
		value.Route = &route
	}
	if value.RTTMS != nil {
		rtt := *value.RTTMS
		value.RTTMS = &rtt
	}
	return value
}
