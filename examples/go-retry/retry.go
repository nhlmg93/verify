package main

import (
	"fmt"
	"time"

	"github.com/nhlmg93/verify/hosts/go/clock"
)

// A client waiting out a Retry-After delay can cancel before the next attempt.
type retryClient struct {
	clock         *clock.Clock
	timer         *clock.Timer
	retries       int
	lastRetryNS   uint64
	skipTimerStop bool
}

func (c *retryClient) retryAfter(delay time.Duration) {
	c.timer = c.clock.AfterFunc(delay, func() {
		c.timer = nil
		c.retries++
		c.lastRetryNS = c.clock.NowNS()
	})
}

func (c *retryClient) cancel() {
	if c.timer != nil && !c.skipTimerStop {
		c.timer.Stop()
	}
	// The planted bug drops the handle but leaves the callback queued.
	c.timer = nil
}

type retryAction struct {
	Op string `json:"op"`
	MS int    `json:"ms,omitempty"`
}

func (c *retryClient) handle(a retryAction) (retryStatus, error) {
	switch a.Op {
	case "RetryAfter":
		c.retryAfter(time.Duration(a.MS) * time.Millisecond)
	case "Cancel":
		c.cancel()
	case "Status":
		// Read without changing the pending retry.
	default:
		return retryStatus{}, fmt.Errorf("retry client: unknown action %q", a.Op)
	}
	return c.status(), nil
}

type retryStatus struct {
	Pending     bool   `json:"pending"`
	Retries     int    `json:"retries"`
	LastRetryNS uint64 `json:"lastRetryNs,string,omitempty"`
}

func (c *retryClient) status() retryStatus {
	return retryStatus{Pending: c.timer != nil, Retries: c.retries, LastRetryNS: c.lastRetryNS}
}
