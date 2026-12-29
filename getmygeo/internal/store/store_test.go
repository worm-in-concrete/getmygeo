package store

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestStore_NewWithSizeAndAnonymous(t *testing.T) {
	s := NewWithSize[int](0)
	if s.Size() != DefaultSize {
		t.Fatalf("Size() = %d, want %d", s.Size(), DefaultSize)
	}
	sNeg := NewWithSize[int](-5)
	if sNeg.Size() != DefaultSize {
		t.Fatalf("NewWithSize(-5).Size() = %d, want %d", sNeg.Size(), DefaultSize)
	}

	r := NewWithSize[string](4)
	if r.Len() != 0 || r.SessionCount() != 0 {
		t.Fatalf("empty store Len=%d Sessions=%d", r.Len(), r.SessionCount())
	}
	if r.Known(0) || r.Known(1) {
		t.Fatal("expected no known sessions in empty store")
	}
	r.Forget(0)
	r.Forget(999) // no-op for unknown session

	if res := r.Poll(0); !res.NewSession || len(res.Entries) != 0 {
		t.Fatalf("empty anonymous Poll = %+v", res)
	}
	if res := r.Poll(42); !res.NewSession || len(res.Entries) != 0 || r.Known(42) {
		t.Fatalf("empty named Poll should not pin session: res=%+v known=%v", res, r.Known(42))
	}

	r.Append("a")
	r.Append("b")
	anon := r.Poll(0)
	if !anon.NewSession || !reflect.DeepEqual(anon.Entries, []string{"a", "b"}) {
		t.Fatalf("anonymous Poll = %+v", anon)
	}
	if r.SessionCount() != 0 {
		t.Fatalf("anonymous Poll must not track session, count=%d", r.SessionCount())
	}
}

func TestStore_AppendWrapAndIncrementalPoll(t *testing.T) {
	s := NewWithSize[int](4)
	for i := 1; i <= 6; i++ {
		s.Append(i)
	}
	if s.Len() != 4 {
		t.Fatalf("Len() = %d, want 4", s.Len())
	}

	// First poll for session 10 returns full live window in chronological order.
	r1 := s.Poll(10)
	if !r1.NewSession || !reflect.DeepEqual(r1.Entries, []int{3, 4, 5, 6}) {
		t.Fatalf("first Poll = %+v, want [3 4 5 6] NewSession=true", r1)
	}
	if !s.Known(10) || s.SessionCount() != 1 {
		t.Fatalf("expected session 10 tracked, known=%v count=%d", s.Known(10), s.SessionCount())
	}

	// Caught-up poll returns empty and NewSession=false.
	r2 := s.Poll(10)
	if r2.NewSession || len(r2.Entries) != 0 {
		t.Fatalf("caught-up Poll = %+v, want empty NewSession=false", r2)
	}

	// Incremental poll returns only newly appended items.
	s.Append(7)
	s.Append(8)
	r3 := s.Poll(10)
	if r3.NewSession || !reflect.DeepEqual(r3.Entries, []int{7, 8}) {
		t.Fatalf("incremental Poll = %+v, want [7 8] NewSession=false", r3)
	}
}

func TestStore_SessionExpiryOnOverwrite(t *testing.T) {
	s := NewWithSize[int](3)
	s.Append(1)
	// Pin two sessions on slot 0 so reverse-index copy loop is exercised.
	s.Poll(100)
	s.Poll(200)
	if s.SessionCount() != 2 {
		t.Fatalf("SessionCount = %d, want 2", s.SessionCount())
	}

	// Two more writes stay clear of slot 0 (write to slots 1 and 2).
	s.Append(2)
	s.Append(3)
	if !s.Known(100) || !s.Known(200) {
		t.Fatal("sessions should still be known before slot 0 is overwritten")
	}

	// Fourth write overwrites slot 0 and expires both pinned sessions.
	s.Append(4)
	if s.Known(100) || s.Known(200) || s.SessionCount() != 0 {
		t.Fatalf("expected both sessions expired, s100=%v s200=%v count=%d", s.Known(100), s.Known(200), s.SessionCount())
	}

	res := s.Poll(100)
	if !res.NewSession || !reflect.DeepEqual(res.Entries, []int{2, 3, 4}) {
		t.Fatalf("Poll after expiry = %+v, want [2 3 4] NewSession=true", res)
	}
}

func TestStore_ForgetAndWaitWakeup(t *testing.T) {
	s := NewWithSize[string](8)
	s.Append("init")
	if res := s.Wait(context.Background(), 1, 200*time.Millisecond); !reflect.DeepEqual(res.Entries, []string{"init"}) {
		t.Fatalf("immediate Wait = %+v, want [init]", res)
	}

	// Timeout returns empty without error.
	start := time.Now()
	if res := s.Wait(context.Background(), 1, 30*time.Millisecond); len(res.Entries) != 0 {
		t.Fatalf("timed-out Wait expected empty, got %+v", res)
	}
	if time.Since(start) < 20*time.Millisecond {
		t.Fatal("Wait returned far earlier than timeout")
	}

	setWaitHook := func() <-chan struct{} {
		ch := make(chan struct{}, 1)
		s.mu.Lock()
		s.waitHook = func() {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		s.mu.Unlock()
		return ch
	}
	t.Cleanup(func() {
		s.mu.Lock()
		s.waitHook = nil
		s.mu.Unlock()
	})

	// Context cancellation unblocks a waiting Wait call.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waitEntered := setWaitHook()
	cancelCh := make(chan Result[string], 1)
	go func() {
		cancelCh <- s.Wait(ctx, 1, 5*time.Second)
	}()
	<-waitEntered
	select {
	case res := <-cancelCh:
		t.Fatalf("Wait returned before ctx cancel: %+v", res)
	default:
	}
	cancel()
	if res := <-cancelCh; len(res.Entries) != 0 {
		t.Fatalf("cancelled Wait expected empty, got %+v", res)
	}

	// Append wakes a waiting Wait call and delivers the new entry.
	waitEntered = setWaitHook()
	resCh := make(chan Result[string], 1)
	go func() {
		resCh <- s.Wait(context.Background(), 1, 5*time.Second)
	}()
	<-waitEntered
	select {
	case res := <-resCh:
		t.Fatalf("Wait returned before Append: %+v", res)
	default:
	}
	s.Append("woken")
	res := <-resCh
	if res.NewSession || !reflect.DeepEqual(res.Entries, []string{"woken"}) {
		t.Fatalf("woken Wait = %+v, want [woken] NewSession=false", res)
	}

	s.Forget(1)
	if s.Known(1) {
		t.Fatal("expected session 1 forgotten")
	}
	s.Forget(1) // idempotent
}

func TestStore_ConcurrentAccess(t *testing.T) {
	s := NewWithSize[int](16)
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			s.Append(i)
		}
	}()

	for sid := uint64(1); sid <= 4; sid++ {
		wg.Add(1)
		go func(id uint64) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				_ = s.Poll(id)
				if i%25 == 0 {
					s.Forget(id)
				}
			}
		}(sid)
	}

	wg.Wait()
	if s.Len() != 16 {
		t.Fatalf("Len() = %d, want 16", s.Len())
	}
}
