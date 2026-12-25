package main

import (
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
)

// Intrusive fixed-capacity LRU cache: 0 allocs on get, 0 allocs on steady-state put/evict.
type lruNode[K comparable, V any] struct {
	key        K
	val        V
	bytes      int
	prev, next int32
}

type lruCache[K comparable, V any] struct {
	mu     sync.Mutex
	cap    int
	budget int
	used   int
	head   int32
	tail   int32
	free   int32
	nodes  []lruNode[K, V]
	index  map[K]int32
}

func newLRUCache[K comparable, V any](capacity, budget int) *lruCache[K, V] {
	return &lruCache[K, V]{
		cap:    capacity,
		budget: budget,
		head:   -1,
		tail:   -1,
		free:   -1,
		nodes:  make([]lruNode[K, V], 0, capacity),
		index:  make(map[K]int32, capacity),
	}
}

func (c *lruCache[K, V]) get(key K) (V, bool) {
	c.mu.Lock()
	idx, ok := c.index[key]
	if !ok {
		c.mu.Unlock()
		var zero V
		return zero, false
	}
	c.moveToFront(idx)
	val := c.nodes[idx].val
	c.mu.Unlock()
	return val, true
}

func (c *lruCache[K, V]) put(key K, val V, size int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if idx, ok := c.index[key]; ok {
		n := &c.nodes[idx]
		c.used += size - n.bytes
		n.val = val
		n.bytes = size
		c.moveToFront(idx)
		c.evictLocked()
		return
	}

	if len(c.index) >= c.cap && c.tail != -1 {
		c.removeLocked(c.tail)
	}

	var idx int32
	if c.free != -1 {
		idx = c.free
		c.free = c.nodes[idx].next
	} else {
		idx = int32(len(c.nodes))
		c.nodes = append(c.nodes, lruNode[K, V]{})
	}

	c.nodes[idx] = lruNode[K, V]{key: key, val: val, bytes: size, prev: -1, next: c.head}
	if c.head != -1 {
		c.nodes[c.head].prev = idx
	} else {
		c.tail = idx
	}
	c.head = idx
	c.index[key] = idx
	c.used += size
	c.evictLocked()
}

func (c *lruCache[K, V]) moveToFront(idx int32) {
	if idx == c.head {
		return
	}
	n := &c.nodes[idx]
	if n.prev != -1 {
		c.nodes[n.prev].next = n.next
	}
	if n.next != -1 {
		c.nodes[n.next].prev = n.prev
	} else {
		c.tail = n.prev
	}
	n.prev = -1
	n.next = c.head
	if c.head != -1 {
		c.nodes[c.head].prev = idx
	}
	c.head = idx
}

func (c *lruCache[K, V]) removeLocked(idx int32) {
	n := &c.nodes[idx]
	if n.prev != -1 {
		c.nodes[n.prev].next = n.next
	} else {
		c.head = n.next
	}
	if n.next != -1 {
		c.nodes[n.next].prev = n.prev
	} else {
		c.tail = n.prev
	}
	delete(c.index, n.key)
	c.used -= n.bytes
	var zeroK K
	var zeroV V
	*n = lruNode[K, V]{key: zeroK, val: zeroV, prev: -1, next: c.free}
	c.free = idx
}

func (c *lruCache[K, V]) evictLocked() {
	for c.tail != -1 && (len(c.index) > c.cap || c.used > c.budget) {
		c.removeLocked(c.tail)
	}
}

// Process-wide lock-free 429 cooldown gate shared by translation and TTS.
const (
	rateGateDefaultCooldown = 2 * time.Second
	rateGateMaxCooldown     = 8 * time.Second
	rateGateJitterMax       = 200 * time.Millisecond
	rateGateRetryJitterPct  = 0.2
)

type rateGate struct {
	until atomic.Int64 // UnixNano deadline; 0 = inactive
}

var sharedRateGate rateGate

func (g *rateGate) isPaused() bool {
	until := g.until.Load()
	if until == 0 {
		return false
	}
	if time.Now().UnixNano() >= until {
		g.until.CompareAndSwap(until, 0)
		return false
	}
	return true
}

func (g *rateGate) pause(d time.Duration) {
	if d <= 0 {
		return
	}
	if d > rateGateMaxCooldown {
		d = rateGateMaxCooldown
	}
	target := time.Now().Add(d).UnixNano()
	for {
		cur := g.until.Load()
		if target <= cur || g.until.CompareAndSwap(cur, target) {
			return
		}
	}
}

func (g *rateGate) wait(ctx context.Context) (bool, error) {
	waited := false
	for {
		until := g.until.Load()
		if until == 0 {
			return waited, nil
		}
		delay := time.Duration(until - time.Now().UnixNano())
		if delay <= 0 {
			g.until.CompareAndSwap(until, 0)
			return waited, nil
		}
		t := time.NewTimer(delay)
		select {
		case <-t.C:
			waited = true
		case <-ctx.Done():
			t.Stop()
			return waited, ctx.Err()
		}
	}
}

func rateGateCooldown(retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}
	return rateGateDefaultCooldown
}

func sleepJitter(ctx context.Context, maxD time.Duration) error {
	if maxD <= 0 {
		return nil
	}
	t := time.NewTimer(time.Duration(rand.Int64N(int64(maxD) + 1)))
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func jitterDuration(d time.Duration, pct float64) time.Duration {
	spread := int64(float64(d) * pct)
	if spread <= 0 || d <= 0 {
		return d
	}
	return time.Duration(int64(d) + rand.Int64N(2*spread+1) - spread)
}
