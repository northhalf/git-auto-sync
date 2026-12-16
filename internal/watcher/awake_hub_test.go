package watcher

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// @description    Verifies awakeHub starts once, broadcasts to all, and honors cancellation.
//
// Test_AwakeHubFansOutAndUnsubscribes confirms that multiple subscribers trigger startSource only
// once, receive broadcasts simultaneously, and that canceling one subscriber stops its deliveries
// while remaining subscribers continue receiving wake events.
//
// @param           t  "test handle used for concurrency assertions"
func Test_AwakeHubFansOutAndUnsubscribes(t *testing.T) {
	var starts atomic.Int32
	var emit func()
	hub := newAwakeHub(func(broadcast func()) error {
		starts.Add(1)
		emit = broadcast
		return nil
	})

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	ch1 := make(chan bool, 2)
	ch2 := make(chan bool, 2)

	if err := hub.subscribe(ctx1, ch1); err != nil {
		t.Fatalf("subscribe 1 failed: %v", err)
	}
	if err := hub.subscribe(ctx2, ch2); err != nil {
		t.Fatalf("subscribe 2 failed: %v", err)
	}

	if got := starts.Load(); got != 1 {
		t.Fatalf("startSource called %d times, want 1", got)
	}

	emit()

	for i, ch := range []chan bool{ch1, ch2} {
		select {
		case v := <-ch:
			if !v {
				t.Fatalf("subscriber %d got false, want true", i+1)
			}
		case <-time.After(time.Second):
			t.Fatalf("subscriber %d timed out waiting for wake event", i+1)
		}
	}

	// Cancel subscriber 1 and wait for its cleanup goroutine to remove it.
	cancel1()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		hub.mu.Lock()
		n := len(hub.subs)
		hub.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	emit()

	select {
	case v := <-ch2:
		if !v {
			t.Fatalf("subscriber 2 got false, want true")
		}
	case <-time.After(time.Second):
		t.Fatalf("subscriber 2 timed out after subscriber 1 canceled")
	}

	select {
	case <-ch1:
		t.Fatal("canceled subscriber 1 received wake event")
	default:
	}
}

// @description    Verifies NotifyWake broadcasts to subscribers registered on manualWakeHub.
//
// @param           t  "test handle used for concurrency assertions"
func Test_NotifyWakeBroadcastsToSubscribers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := make(chan bool, 2)
	if err := manualWakeHub.subscribe(ctx, ch); err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}

	NotifyWake()

	select {
	case got := <-ch:
		if !got {
			t.Fatal("NotifyWake delivered false, want true")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for NotifyWake event")
	}
}
