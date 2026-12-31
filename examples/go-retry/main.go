// Command go-retry serves a local Tear test using the trial's virtual clock.
// RetryAfter and Advance draw delays in milliseconds. Cancelling must stop the
// callback, not just hide it from Status. Replay the printed token to check.
//
//	CGO_ENABLED=0 go build -o /tmp/go-retry ./examples/go-retry
//	tear test --host /tmp/go-retry --plant-bug --seed 1
//	tear test --host /tmp/go-retry --plant-bug --replay "$TOKEN" --twice
//	tear test --host /tmp/go-retry --fixed
package main

import (
	"log"
	"time"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/gen"
)

const retryBug = "retry-after-cancel"

var retryTest = host.Test{
	ID:          "go-retry",
	Description: "Retry exactly once at the deadline unless cancelled",
	MaxSteps:    16,
	Bug:         retryBug,
	Hosts:       []string{"client"},
	Open:        openRetry,
}

func main() {
	if err := host.Serve(retryTest); err != nil {
		log.Fatal(err)
	}
}

func timedAction(op string) host.Choice {
	return host.Generated(op, gen.Object(map[string]gen.Descriptor{
		"op": gen.Constant(op),
		"ms": gen.Int(1, 10),
	}))
}

// The model knows the promised deadline, not the app's timer queue.
type retryModel struct {
	DeadlineNS  uint64 `json:"deadlineNs,string,omitempty"`
	Retries     int    `json:"retries"`
	LastRetryNS uint64 `json:"lastRetryNs,string,omitempty"`
}

func (m *retryModel) act(w *host.World, a retryAction) error {
	d := time.Duration(a.MS) * time.Millisecond
	switch a.Op {
	case "RetryAfter":
		m.DeadlineNS = w.Clock.NowNS() + uint64(d)
	case "Cancel":
		m.DeadlineNS = 0
	case "Advance":
		if m.DeadlineNS != 0 && w.Clock.NowNS()+uint64(d) >= m.DeadlineNS {
			m.Retries++
			m.LastRetryNS = m.DeadlineNS
			m.DeadlineNS = 0
		}
		return w.Advance(d)
	}
	return w.Send("client", a)
}

func openRetry(ctx *host.Context) (*host.Trial, error) {
	client := retryClient{clock: ctx.Clock, skipTimerStop: ctx.Bug == retryBug}
	status := host.Exact(retryAction{Op: "Status"})
	cancel := host.Exact(retryAction{Op: "Cancel"})
	retryAfter, advance := timedAction("RetryAfter"), timedAction("Advance")
	var model retryModel
	return &host.Trial{
		Apps: map[string]host.App{
			"client": {
				Handle:  host.Handle(client.handle),
				Observe: func() any { return client.status() },
			},
		},
		State: func() any { return model },
		Choices: func(*host.World) ([]host.Choice, error) {
			next := retryAfter
			if client.status().Pending {
				next = cancel
			}
			return []host.Choice{status, advance, next}, nil
		},
		Act: host.Act(model.act),
		// The snapshot taken in this very step must include all due callbacks.
		Check: func(w *host.World) error {
			got, err := host.Decode[retryStatus](w.Snapshots["client"])
			if err != nil {
				return err
			}
			want := retryStatus{
				Pending:     model.DeadlineNS != 0,
				Retries:     model.Retries,
				LastRetryNS: model.LastRetryNS,
			}
			return host.Equal("retry-status", want, got)
		},
	}, nil
}
