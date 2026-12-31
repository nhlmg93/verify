//go:build !sim

package gosim_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/chucklehead-dev/gosim/metatesting"
)

type choice struct {
	kind  string
	n     int
	value int
}

type recordChooser struct {
	schedLast bool
	choices   []choice
}

func (c *recordChooser) Choose(kind string, n int) int {
	value := 0
	if c.schedLast && kind == "sched" {
		value = n - 1
	}
	c.choices = append(c.choices, choice{kind: kind, n: n, value: value})
	return value
}

func runRemote(t *testing.T, mt *metatesting.MetaT, test string, schedLast bool, extraEnv []string) (*metatesting.RunResult, []choice) {
	t.Helper()
	chooser := &recordChooser{schedLast: schedLast}
	result, err := mt.RunWith(t, &metatesting.RunConfig{
		Test:     test,
		Seed:     1,
		ExtraEnv: extraEnv,
	}, chooser, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result, chooser.choices
}

func runStaleUpdate(t *testing.T, mt *metatesting.MetaT, schedLast bool, extraEnv []string) (*metatesting.RunResult, []choice) {
	t.Helper()
	return runRemote(t, mt, "TestStaleUpdate", schedLast, extraEnv)
}

func TestStaleUpdateRemoteSchedules(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)

	bugRun, bugCases := runStaleUpdate(t, mt, false, []string{"VERIFY_PLANT_BUG=1"})
	if bugRun.Failed {
		t.Fatalf("default nominal schedule failed planted bug: %s", bugRun.Err)
	}
	fixedRun, fixedCases := runStaleUpdate(t, mt, false, nil)
	if fixedRun.Failed {
		t.Fatalf("default nominal schedule failed fixed path: %s", fixedRun.Err)
	}
	if !slices.Equal(bugCases, fixedCases) {
		t.Fatal("fixed path changed choices under the default schedule")
	}

	bugRun, nonDefaultCase := runStaleUpdate(t, mt, true, []string{"VERIFY_PLANT_BUG=1"})
	if !bugRun.Failed {
		t.Fatal("non-default goroutine schedule passed planted bug")
	}
	if !strings.Contains(string(bugRun.LogOutput), "stale update: older response overwrote newer value") {
		t.Fatalf("failure did not come from stale update check: %s", bugRun.LogOutput)
	}
	fixedRun, nonDefaultFixedCase := runStaleUpdate(t, mt, true, nil)
	if fixedRun.Failed {
		t.Fatalf("non-default goroutine schedule failed fixed path: %s", fixedRun.Err)
	}
	// The failing run stops at t.Fatal before later test-framework cleanup
	// choices, so compare every choice up to and including the failure.
	if len(nonDefaultCase) > len(nonDefaultFixedCase) ||
		!slices.Equal(nonDefaultCase, nonDefaultFixedCase[:len(nonDefaultCase)]) {
		t.Fatal("fixed path changed choices under the non-default schedule")
	}
}

func TestVirtualGosimRemote(t *testing.T) {
	mt := metatesting.ForCurrentPackage(t)
	for _, test := range []string{
		"TestGosimVirtualTime",
		"TestGosimVirtualNet",
		"TestGosimVirtualDiskCrashStates",
	} {
		for _, schedLast := range []bool{false, true} {
			result, _ := runRemote(t, mt, test, schedLast, nil)
			if result.Failed {
				t.Fatalf("%s (schedLast=%v) failed: %s", test, schedLast, result.Err)
			}
		}
	}
}
