package watcher

import (
	"context"
	"sync"
)

// awakeHub starts a process-wide wake notification source at most once and broadcasts resume events
// to all active repository watchers. Keeping a single platform subscription per process prevents
// individual watcher restarts or removals from closing shared D-Bus connections or leaking
// OS callbacks.
type awakeHub struct {
	mu          sync.Mutex
	once        sync.Once
	startErr    error
	subs        map[chan<- bool]struct{}
	startSource func(broadcast func()) error
}

// @description    Creates a wake event hub backed by a platform starter function.
//
// newAwakeHub builds a hub that invokes startSource lazily on the first subscriber and fans out
// every broadcast call to all active subscriber channels.
//
// @param           startSource  "platform starter invoked once with the hub's broadcast callback"
//
// @return          *awakeHub    "initialized wake hub"
func newAwakeHub(startSource func(broadcast func()) error) *awakeHub {
	return &awakeHub{
		subs:        make(map[chan<- bool]struct{}),
		startSource: startSource,
	}
}

// @description    Subscribes a watcher channel to wake events until ctx is canceled.
//
// subscribe ensures the underlying wake source has started, registers out for broadcast delivery,
// and removes out when ctx is canceled without tearing down the shared platform source.
//
// @param           ctx    "context whose cancellation unregisters out"
//
// @param           out    "buffered channel receiving wake events"
//
// @return          error  "error returned by the platform wake source starter, if any"
func (h *awakeHub) subscribe(ctx context.Context, out chan<- bool) error {
	h.once.Do(func() {
		if h.startSource != nil {
			h.startErr = h.startSource(h.broadcast)
		}
	})
	if h.startErr != nil {
		return h.startErr
	}

	// Register only when the context is still active so an already-canceled caller never leaks a slot.
	if ctx.Err() != nil {
		return nil
	}

	h.mu.Lock()
	h.subs[out] = struct{}{}
	h.mu.Unlock()

	go func() {
		<-ctx.Done()
		h.mu.Lock()
		delete(h.subs, out)
		h.mu.Unlock()
	}()

	return nil
}

// @description    Broadcasts a wake event to every active subscriber without blocking.
//
// broadcast delivers true to each registered subscriber channel. Channels whose buffer is full skip
// the extra event safely because a wake trigger only needs to schedule a single immediate sync.
func (h *awakeHub) broadcast() {
	h.mu.Lock()
	defer h.mu.Unlock()

	for ch := range h.subs {
		select {
		case ch <- true:
		default:
		}
	}
}

// manualWakeHub lets host runtimes without a system sleep daemon (such as Android) broadcast wake
// or connectivity-restore events into all running repository watchers.
var manualWakeHub = newAwakeHub(nil)

// @description    Broadcasts a manual wake event to all subscribed watchers.
//
// NotifyWake signals every active watcher subscribed to manualWakeHub to run an immediate sync
// pass, allowing mobile platforms to trigger synchronization when network connectivity returns or
// the device wakes.
func NotifyWake() {
	manualWakeHub.broadcast()
}
