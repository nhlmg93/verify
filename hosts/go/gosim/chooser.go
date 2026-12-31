package gosim

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/nhlmg93/verify/hosts/go/schedule"
)

// Limits bound the total wire log too, not just one allocation. Never silently
// fall back to a different scheduler when an execution runs out of budget.
const (
	maxDecisions = 4096
	maxSlots     = 65536
	maxKindBytes = 96
)

type chooser struct {
	scheduler     *schedule.Scheduler
	rng           *rand.Rand
	counts        map[string]int
	points, slots int
}

func (c *chooser) choose(kind string, n int) (int, error) {
	if n <= 0 || uint64(n) > 1<<32 || kind == "" || len(kind) > maxKindBytes || strings.ContainsAny(kind, "\x00\r\n") {
		return 0, fmt.Errorf("gosim: invalid %q choice width %d", kind, n)
	}
	// These are implementation entropy draws (including the mandatory
	// 65536-way seed choice). Recompute them from the Tear trial seed rather
	// than treating hash table maintenance as thousands of runnable tasks.
	switch kind {
	case "seed", "map", "map.free", "rand":
		return c.rng.IntN(n), nil
	}
	if c.points >= maxDecisions || n > maxSlots-c.slots {
		return 0, fmt.Errorf("gosim: schedule exceeds %d decisions or %d total options; reduce the simulated scenario", maxDecisions, maxSlots)
	}
	c.points++
	c.slots += n
	c.counts[kind]++
	// The remote chooser gives us an ordered set of slots, not goroutine
	// IDs. A slot in one call must not inherit a demotion from an unrelated
	// call. Unique task IDs preserve that order; repeatable labels let Tear
	// address deviations by kind, width, occurrence and slot.
	options := make([]schedule.Task, n)
	for i := range options {
		options[i] = schedule.Task{ID: strconv.Itoa(c.slots - n + i), Label: kind + ":" + strconv.Itoa(i)}
	}
	return c.scheduler.Pick(options), nil
}
