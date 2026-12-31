package main

import (
	"testing"
	"time"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/clock"
)

func TestRetryDeadline(t *testing.T) {
	const start = 123
	const deadline = start + uint64(5*time.Millisecond)
	retried := retryStatus{Retries: 1, LastRetryNS: deadline}
	for _, tc := range []struct {
		name   string
		bug    string
		cancel bool
		want   retryStatus
	}{
		{"retry once", "", false, retried},
		{"cancel just before deadline", "", true, retryStatus{}},
		{"forgot to stop timer", retryTest.Bug, true, retried},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &host.Context{Clock: clock.New(start), Bug: tc.bug}
			trial, err := retryTest.Open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			app := trial.Apps["client"]
			if _, err := app.Handle([]byte(`{"op":"RetryAfter","ms":5}`)); err != nil {
				t.Fatal(err)
			}
			if err := ctx.Clock.AdvanceTo(deadline - 1); err != nil {
				t.Fatal(err)
			}
			if got := app.Observe(); got != (retryStatus{Pending: true}) {
				t.Fatalf("before deadline: got %+v, want a pending retry", got)
			}
			if tc.cancel {
				if _, err := app.Handle([]byte(`{"op":"Cancel"}`)); err != nil {
					t.Fatal(err)
				}
			}
			// Jump past the deadline: the callback sees its due time, not the end of the jump.
			if err := ctx.Clock.AdvanceTo(deadline + uint64(time.Second)); err != nil {
				t.Fatal(err)
			}
			if got := app.Observe(); got != tc.want {
				t.Fatalf("after deadline: got %+v, want %+v", got, tc.want)
			}
		})
	}
}
