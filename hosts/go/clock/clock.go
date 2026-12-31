// Package clock provides a trial-local virtual clock. Only AdvanceTo runs
// timers; the package neither reads nor replaces the system clock.
package clock

import (
	"container/heap"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
)

const maxCallbacksPerAdvance = 10_000

// Clock tracks host time in Unix-epoch nanoseconds. Its zero value starts at
// the epoch. Methods are safe for concurrent use; do not copy a Clock after use.
type Clock struct {
	advance  sync.Mutex // one driver, even while a callback runs without mu
	mu       sync.Mutex
	nowNS    uint64
	nextSeq  uint64
	revision uint64
	timers   timerQueue
}

// New starts a trial at the host's open request time.
func New(nowNS uint64) *Clock {
	return &Clock{nowNS: nowNS}
}

// NowNS returns the virtual time, which is the timer's deadline during a callback.
func (c *Clock) NowNS() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nowNS
}

// Revision changes whenever time advances or a timer is added, fired or stopped.
// It lets the host detect work even if the next deadline stays the same.
func (c *Clock) Revision() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.revision
}

// NextTimerNS returns a snapshot of the earliest pending deadline, or nil if
// there is none. A timer due at zero is distinct from an empty queue.
func (c *Clock) NextTimerNS() *uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.timers) == 0 {
		return nil
	}
	due := c.timers[0].dueNS
	return &due
}

// Timer is a one-shot timer handle. Do not copy it.
type Timer struct {
	clock *Clock
	dueNS uint64
	seq   uint64
	index int // heap position, or -1 once stopped or claimed by AdvanceTo
	fn    func()
}

// AfterFunc queues fn for delay from now. Nonpositive delays are due now,
// not run inline. Deadlines beyond the protocol's uint64 range saturate.
func (c *Clock) AfterFunc(delay time.Duration, fn func()) *Timer {
	if fn == nil {
		panic("clock: nil timer callback")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delayNS := uint64(max(delay, 0))
	t := &Timer{
		clock: c,
		dueNS: c.nowNS + min(delayNS, math.MaxUint64-c.nowNS),
		seq:   c.nextSeq,
		fn:    fn,
	}
	c.nextSeq++
	c.revision++
	heap.Push(&c.timers, t)
	return t
}

// Stop reports whether it cancelled a pending callback. It does not wait for
// a callback that AdvanceTo has already claimed.
func (t *Timer) Stop() bool {
	c := t.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.index < 0 {
		return false
	}
	heap.Remove(&c.timers, t.index)
	c.revision++
	t.fn = nil
	return true
}

// AdvanceTo runs callbacks synchronously by deadline, then registration order.
// Callbacks may stop or queue timers, including more due in this advance.
// Backwards and overlapping advances are rejected. If more than 10,000 callbacks
// are due, the clock stops at the last firing and leaves the rest pending.
func (c *Clock) AdvanceTo(nowNS uint64) error {
	if !c.advance.TryLock() {
		return errors.New("clock: AdvanceTo already in progress")
	}
	defer c.advance.Unlock()
	for fired := 0; ; fired++ {
		fn, err := c.takeDue(nowNS, fired)
		if fn == nil {
			return err
		}
		fn()
	}
}

// Claim one callback or finish the advance atomically with respect to AfterFunc.
func (c *Clock) takeDue(target uint64, fired int) (func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if target < c.nowNS {
		return nil, fmt.Errorf("clock: cannot advance backwards from %d to %d ns", c.nowNS, target)
	}
	if len(c.timers) == 0 || c.timers[0].dueNS > target {
		if target != c.nowNS {
			c.revision++
		}
		c.nowNS = target
		return nil, nil
	}
	if fired >= maxCallbacksPerAdvance {
		return nil, fmt.Errorf("clock: timer storm: %d callbacks fired advancing to %d ns and more are due", fired, target)
	}
	t := heap.Pop(&c.timers).(*Timer)
	c.revision++
	c.nowNS = t.dueNS
	fn := t.fn
	t.fn = nil
	return fn, nil
}

type timerQueue []*Timer

func (q timerQueue) Len() int { return len(q) }

func (q timerQueue) Less(i, j int) bool {
	if q[i].dueNS == q[j].dueNS {
		return q[i].seq < q[j].seq
	}
	return q[i].dueNS < q[j].dueNS
}

func (q timerQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}

func (q *timerQueue) Push(x any) {
	t := x.(*Timer)
	t.index = len(*q)
	*q = append(*q, t)
}

func (q *timerQueue) Pop() any {
	i := len(*q) - 1
	t := (*q)[i]
	(*q)[i] = nil
	*q = (*q)[:i]
	t.index = -1
	return t
}
