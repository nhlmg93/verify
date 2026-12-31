// Command go-queue lets tear interleave two workers claiming the same FIFO job.
//
//	CGO_ENABLED=0 go build -o /tmp/go-queue ./examples/go-queue
//	tear test --host /tmp/go-queue --test go-queue --concurrency 2 --schedule random --seed 1 --runs 20 --plant-bug
//
// Add --twice to the printed replay command. Replace --plant-bug with --fixed
// to run the same interleaving with the stale claim rejected.
package main

import (
	"container/list"
	"fmt"
	"log"
	"slices"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

const staleClaimBug = "stale-claim"

type jobID int

type jobQueue struct {
	pending    list.List
	nextID     jobID
	allowStale bool
}

func (q *jobQueue) enqueue() {
	q.nextID++
	q.pending.PushBack(q.nextID)
}

// A worker reads the head, then commits its claim. Zero means no job won.
func (q *jobQueue) beginClaim() func() jobID {
	job := q.pending.Front()
	return func() jobID {
		if job == nil || (!q.allowStale && q.pending.Front() != job) {
			return 0
		}
		// Remove returns the value even if another worker already removed job.
		return q.pending.Remove(job).(jobID)
	}
}

// Each request stays runnable until it finishes. A claim yields between read
// and commit; the default order runs each request to completion before the next.
func queueRound(ctx *host.Context, q *jobQueue, actions []string) ([]jobID, error) {
	ready := make([]schedule.Task, len(actions))
	slots := make([]int, len(actions))
	for i, action := range actions {
		ready[i] = schedule.Task{ID: fmt.Sprintf("%d:%s", i, action)}
		slots[i] = i
	}
	commit := make([]func() jobID, len(actions))
	replies := make([]jobID, len(actions))
	for len(ready) > 0 {
		pick := ctx.Scheduler.Pick(ready)
		i := slots[pick] // Round returns replies in send order, not completion order.
		switch actions[i] {
		case "enqueue":
			q.enqueue()
		case "claim":
			if commit[i] == nil {
				commit[i] = q.beginClaim()
				continue
			}
			replies[i] = commit[i]()
		default:
			return nil, fmt.Errorf("unknown queue action %q", actions[i])
		}
		ready = slices.Delete(ready, pick, pick+1)
		slots = slices.Delete(slots, pick, pick+1)
	}
	return replies, nil
}

var queueTest = host.Test{
	ID:          "go-queue",
	Description: "A job can be claimed at most once",
	Hosts:       []string{"queue"},
	Bug:         staleClaimBug,
	Concurrency: 2,
	MaxSteps:    16,
	Open:        openQueue,
}

func openQueue(ctx *host.Context) (*host.Trial, error) {
	q := &jobQueue{allowStale: ctx.Bug == staleClaimBug}
	claimed := make(map[jobID]bool)
	round := func(actions []string) ([]jobID, error) {
		return queueRound(ctx, q, actions)
	}
	return &host.Trial{
		Apps: map[string]host.App{
			"queue": {
				Handle: host.Handle(func(action string) (jobID, error) {
					replies, err := round([]string{action})
					if err != nil {
						return 0, err
					}
					return replies[0], nil
				}),
				Round:   host.Round(round),
				Observe: func() any { return q.pending.Len() },
			},
		},
		Choices: func(w *host.World) ([]host.Choice, error) {
			pending, err := host.Decode[int](w.Snapshots["queue"])
			if err != nil {
				return nil, err
			}
			choices := []host.Choice{host.Exact("enqueue")}
			if pending > 0 {
				choices = append(choices, host.Exact("claim"))
			}
			return choices, nil
		},
		Act: host.Act(func(w *host.World, action string) error {
			return w.Send("queue", action)
		}),
		Reply: host.Reply(func(_ *host.World, _ host.Sent, job jobID) error {
			if job == 0 {
				return nil
			}
			if claimed[job] {
				return host.Assert(false, "duplicate-claim", fmt.Sprintf("job %d was claimed twice", job))
			}
			claimed[job] = true
			return nil
		}),
	}, nil
}

func main() {
	if err := host.Serve(queueTest); err != nil {
		log.Fatal(err)
	}
}
