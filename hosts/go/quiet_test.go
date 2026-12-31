package host_test

import (
	"testing"
	"time"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

func TestReadOnlyHooksRejectTimerAndSchedulerWork(t *testing.T) {
	for _, where := range []string{"choices", "observe", "check", "state", "nextTimer", "reset", "continue"} {
		t.Run(where, func(t *testing.T) {
			test := echoTest(func(c *host.Context, trial *host.Trial) {
				app := trial.Apps["echo"]
				mutating := func() any { c.Scheduler.Pick([]schedule.Task{{ID: "x"}}); return 0 }
				switch where {
				case "choices":
					trial.Choices = func(*host.World) ([]host.Choice, error) { c.Clock.AfterFunc(0, func() {}).Stop(); return nil, nil }
				case "reset":
					trial.Check = func(*host.World) error { c.Scheduler.Begin(nil); return nil }
				case "continue":
					trial.Check = func(*host.World) error { c.Scheduler.Continue(nil); return nil }
				case "observe":
					app.Observe = mutating
				case "state":
					trial.State = mutating
				case "check":
					trial.Check = func(*host.World) error { c.Clock.AfterFunc(time.Second, func() {}); return nil }
				case "nextTimer":
					app.NextTimerNS = func() *uint64 { mutating(); return nil }
				}
				trial.Apps["echo"] = app
			})
			results := runHost(t, test, open, choices)
			if where == "choices" {
				results[1].failed(t, "settle-did-work", "")
			} else {
				results[0].failed(t, "settle-did-work", "")
			}
		})
	}
}

func TestTrialRandomnessDoesNotAdvanceScheduler(t *testing.T) {
	ctx := host.Context{Seed: 0, Scheduler: new(schedule.Scheduler)}
	rng := ctx.NewRNG()
	if rng.Uint64() != 16294208416658607535 || rng.Uint64() != 7960286522194355700 || ctx.Scheduler.Revision() != 0 {
		t.Fatal("trial random stream differs from Tear's SplitMix64 vectors")
	}
}

func TestImmediateBootTimersRunBeforeInitialCheck(t *testing.T) {
	test := echoTest(func(c *host.Context, trial *host.Trial) {
		count := 0
		c.Clock.AfterFunc(0, func() { count++; c.Clock.AfterFunc(0, func() { count++ }) })
		app := trial.Apps["echo"]
		app.Observe = func() any { return count }
		trial.Apps["echo"] = app
		trial.Check = func(w *host.World) error { return host.Equal("initial", 2, w.Snapshots["echo"]) }
	})
	r := runHost(t, test, open, settle)
	r[0].success(t, "")
	r[1].success(t, "2")
}

func TestOpenRollbackClosesUndeclaredApps(t *testing.T) {
	closed := 0
	test := echoTest(func(c *host.Context, trial *host.Trial) {
		trial.Apps["extra"] = host.App{Close: func() error { closed++; return nil }}
	})
	runHost(t, test, open)[0].failed(t, "defect", "")
	if closed != 1 {
		t.Fatalf("closed extra app %d times", closed)
	}
}
