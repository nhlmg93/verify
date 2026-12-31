package main

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

func TestQueueFIFO(t *testing.T) {
	var q jobQueue
	q.enqueue()
	q.enqueue()
	for _, want := range []jobID{1, 2, 0} {
		commit := q.beginClaim()
		if got := commit(); got != want {
			t.Fatalf("claim = %d, want %d", got, want)
		}
	}
}

func TestClaimSchedule(t *testing.T) {
	// Let worker 0 read, then switch to worker 1 before worker 0 commits.
	// Worker 1 finishes first, but its reply still belongs in slot 1.
	overlap := []schedule.ReplayDecision{{At: 1, Pick: 1}}
	for _, tc := range []struct {
		name    string
		bug     string
		replay  []schedule.ReplayDecision
		want    []any
		failure string
	}{
		{"serial", queueTest.Bug, nil, []any{jobID(1), jobID(0)}, ""},
		{"overlap", queueTest.Bug, overlap, []any{jobID(1), jobID(1)}, "duplicate-claim"},
		{"fixed", "", overlap, []any{jobID(0), jobID(1)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &host.Context{Bug: tc.bug, Scheduler: new(schedule.Scheduler)}
			trial, err := queueTest.Open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			app := trial.Apps["queue"]
			if _, err := app.Handle(json.RawMessage(`"enqueue"`)); err != nil {
				t.Fatal(err)
			}
			ctx.Scheduler.Begin(&schedule.Schedule{Calls: 2, Replay: tc.replay})
			claim := json.RawMessage(`"claim"`)
			got, err := app.Round([]json.RawMessage{claim, claim})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("claim replies = %v, want %v", got, tc.want)
			}
			for i, reply := range got {
				raw, err := json.Marshal(reply)
				if err != nil {
					t.Fatal(err)
				}
				err = trial.Reply(&host.World{Context: ctx}, host.Sent{Host: "queue", Action: claim}, raw)
				if i == 1 && tc.failure != "" {
					var failure *host.Failure
					if !errors.As(err, &failure) || failure.Name != tc.failure {
						t.Fatalf("second reply: got %v, want %s", err, tc.failure)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
