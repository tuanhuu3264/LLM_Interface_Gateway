package admission

import (
	"sync"
	"testing"
	"time"
)

func TestRejectsRequestNPlusOneFast(t *testing.T) {
	c := New(3, 0)
	rejected := 0
	c.OnReject = func() { rejected++ }
	var rel []func()
	for i := 0; i < 3; i++ {
		r, ok := c.TryAcquire()
		if !ok {
			t.Fatalf("request %d rejected", i)
		}
		rel = append(rel, r)
	}
	start := time.Now()
	_, ok := c.TryAcquire()
	if ok || rejected != 1 {
		t.Fatalf("N+1 admitted=%v rejected=%d", ok, rejected)
	}
	if d := time.Since(start); d > 10*time.Millisecond {
		t.Fatalf("rejection took %v, want <= 10 ms", d)
	}
	rel[0]()
	if _, ok := c.TryAcquire(); !ok {
		t.Fatal("slot not reusable after release")
	}
}

func TestReleaseIsIdempotent(t *testing.T) {
	c := New(1, 0)
	r, _ := c.TryAcquire()
	r()
	r() // a second call must not free someone else's slot
	a, ok1 := c.TryAcquire()
	_, ok2 := c.TryAcquire()
	if !ok1 || ok2 {
		t.Fatalf("ok1=%v ok2=%v", ok1, ok2)
	}
	a()
}

func TestPerBackendLimit(t *testing.T) {
	c := New(10, 2)
	r1, ok1 := c.TryAcquireBackend("a")
	_, ok2 := c.TryAcquireBackend("a")
	_, ok3 := c.TryAcquireBackend("a")
	_, okB := c.TryAcquireBackend("b")
	if !ok1 || !ok2 || ok3 || !okB {
		t.Fatalf("limits wrong: %v %v %v %v", ok1, ok2, ok3, okB)
	}
	r1()
	if _, ok := c.TryAcquireBackend("a"); !ok {
		t.Fatal("slot not freed")
	}
}

func TestConcurrentNeverExceedsLimit(t *testing.T) {
	c := New(5, 0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	cur, peak := 0, 0
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, ok := c.TryAcquire()
			if !ok {
				return
			}
			mu.Lock()
			cur++
			if cur > peak {
				peak = cur
			}
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			cur--
			mu.Unlock()
			r()
		}()
	}
	wg.Wait()
	if peak > 5 {
		t.Fatalf("peak concurrency %d exceeds limit 5", peak)
	}
}
