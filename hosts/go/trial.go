package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nhlmg93/verify/hosts/go/clock"
	"github.com/nhlmg93/verify/hosts/go/internal/wire"
	"github.com/nhlmg93/verify/hosts/go/schedule"
)

// A session lives from open to close. It is never reused by another trial.
type session struct {
	test           Test
	model          *Trial
	ctx            *Context
	node           string
	step           int
	offered        bool
	counts         map[string]int
	snapshots      map[string]json.RawMessage
	calls          []Call
	events         []Event
	emitted        int
	labels         []wire.Label
	sends, pending []pendingSend
	commands       []json.RawMessage
	reported       int
	forced         uint64
}

func (s *session) world(mode string) *World {
	return &World{Context: s.ctx, Step: s.step, Calls: s.calls, Snapshots: s.snapshots, Events: s.events, trial: s, mode: mode}
}

func (s *session) open(request wire.Request) error {
	s.ctx = &Context{Seed: request.Seed, Bug: request.Bug, URLs: request.URLs, DataDir: request.DataDir, SharedDir: request.SharedDir, RecordDir: request.RecordDir, Restart: request.Restart, Clock: clock.New(request.NowNS), Scheduler: new(schedule.Scheduler)}
	s.counts = make(map[string]int)
	var err error
	s.model, err = s.test.Open(s.ctx)
	if err != nil {
		return err
	}
	if s.model == nil || s.model.Choices == nil {
		return fmt.Errorf("host: %s needs a trial with Choices", s.test.ID)
	}
	if len(s.model.Apps) != len(s.test.Hosts) {
		return fmt.Errorf("host: %s must open exactly its declared apps", s.test.ID)
	}
	for _, name := range s.test.Hosts {
		if s.model.Apps[name].Handle == nil {
			return fmt.Errorf("host: missing Handle for %q", name)
		}
	}
	if err := s.settle(); err != nil {
		return err
	}
	if err := s.observe(); err != nil {
		return err
	}
	return s.check()
}

func (s *session) close() error {
	if s.model == nil {
		return nil
	}
	var errs []error
	// Roll back partially opened and invalid models as well as normal trials.
	var extra []string
	for name := range s.model.Apps {
		if !slices.Contains(s.test.Hosts, name) {
			extra = append(extra, name)
		}
	}
	slices.Sort(extra)
	names := append(slices.Clone(s.test.Hosts), extra...)
	for i := len(names) - 1; i >= 0; i-- {
		if closeApp := s.model.Apps[names[i]].Close; closeApp != nil {
			errs = append(errs, guard(closeApp))
		}
	}
	if s.model.Close != nil {
		errs = append(errs, guard(s.model.Close))
	}
	return errors.Join(errs...)
}

func (s *session) drainTimers() error {
	if err := s.ctx.Clock.AdvanceTo(s.ctx.Clock.NowNS()); err != nil {
		return problem("no-quiet", "%v", err)
	}
	return nil
}

func (s *session) settle() error {
	if err := s.drainTimers(); err != nil {
		return err
	}
	for _, name := range s.test.Hosts {
		if fn := s.model.Apps[name].Settle; fn != nil {
			if err := fn(); err != nil {
				return problem("no-quiet", "%s: %v", name, err)
			}
		}
	}
	return s.drainTimers()
}

// Inspect only SDK-controlled work; arbitrary goroutine activity is invisible.
func (s *session) readOnly(hook string, fn func() error) error {
	before := s.ctx.Clock.Revision()
	revision := s.ctx.Scheduler.Revision()
	if err := fn(); err != nil {
		return err
	}
	if before != s.ctx.Clock.Revision() || revision != s.ctx.Scheduler.Revision() {
		return problem("settle-did-work", "%s scheduled application work", hook)
	}
	return nil
}

func (s *session) observe() error { return s.readOnly("observe", s.takeSnapshots) }

func (s *session) takeSnapshots() error {
	s.snapshots = make(map[string]json.RawMessage)
	for _, name := range s.test.Hosts {
		if fn := s.model.Apps[name].Observe; fn != nil {
			raw, err := wire.Marshal(fn())
			if err != nil {
				return err
			}
			s.snapshots[name] = raw
		}
	}
	return nil
}

func (s *session) check() error {
	if s.model.Check == nil {
		return nil
	}
	return s.readOnly("check", func() error {
		w := s.world("check")
		if err := s.model.Check(w); err != nil {
			return err
		}
		return w.err
	})
}

func (s *session) nextTimer() *uint64 {
	next := s.ctx.Clock.NextTimerNS()
	for _, name := range s.test.Hosts {
		if fn := s.model.Apps[name].NextTimerNS; fn != nil {
			if n := fn(); n != nil && (next == nil || *n < *next) {
				next = n
			}
		}
	}
	return next
}

func (s *session) stepRequest(reqs []wire.Request, replies []wire.Reply) error {
	req := reqs[0]
	switch req.Op {
	case "open":
		return s.open(req)
	case "evict":
		return problem("protocol", "local host cannot be evicted")
	case "choices", "act":
		if !s.offered {
			s.step++
			s.events = nil
			s.emitted = 0
		}
		s.offered = req.Op == "choices"
		s.ctx.Scheduler.Begin(req.Runtime)
		s.reported, s.forced = 0, 0
	case "turn":
		if req.Deliver != nil {
			return problem("protocol", "local host does not accept network deliveries")
		}
		s.ctx.Scheduler.Continue(req.Runtime)
		s.reported, s.forced = 0, 0
	case "check":
		s.offered = false
	}
	if req.Op == "choices" || req.Op == "reply" || req.Op == "check" {
		s.calls = req.Calls
	}
	now := s.ctx.Clock.NowNS()
	for _, r := range reqs {
		now = max(now, r.NowNS)
	}
	if req.Op == "turn" || req.Op == "settle" || now > s.ctx.Clock.NowNS() {
		if err := s.ctx.Clock.AdvanceTo(now); err != nil {
			return problem("no-quiet", "%v", err)
		}
	}
	var err error
	switch req.Op {
	case "choices":
		return s.readOnly("choices", func() error {
			w := s.world("choices")
			choices, e := s.model.Choices(w)
			if e != nil {
				return e
			}
			if w.err != nil {
				return w.err
			}
			if choices == nil {
				choices = []Choice{}
			}
			replies[0].Result, err = wire.Marshal(map[string]any{"choices": choices})
			return err
		})
	case "act":
		return s.actions(reqs, replies)
	case "reply":
		return s.reportReplies()
	case "check":
		return s.check()
	case "turn":
		return s.settle()
	case "settle":
		if e := s.settle(); e != nil {
			return e
		}
		if e := s.observe(); e != nil {
			return e
		}
		if len(s.test.Hosts) == 1 {
			replies[0].Result = s.snapshots[s.test.Hosts[0]]
			if replies[0].Result == nil {
				replies[0].Result = json.RawMessage("null")
			}
		} else {
			replies[0].Result, err = wire.Marshal(s.snapshots)
		}
	default:
		return problem("protocol", "unsupported op %q", req.Op)
	}
	return err
}

// All requests in one round receive an answer. Shared events, decisions and
// commands travel on just the first reply; otherwise replay counts them twice.
func (s *session) handle(reqs []wire.Request) []wire.Reply {
	replies := make([]wire.Reply, len(reqs))
	for i, req := range reqs {
		replies[i] = wire.Reply{ID: req.ID, Node: s.node}
	}
	s.labels = nil
	err := guard(func() error { return s.stepRequest(reqs, replies) })
	if s.model != nil {
		finishErr := guard(func() error {
			return s.readOnly("state or timer observation", func() error {
				var state json.RawMessage
				if s.model.State != nil {
					raw, e := wire.Marshal(s.model.State())
					if e != nil {
						return e
					}
					state = raw
				}
				next := s.nextTimer()
				for i := range replies {
					replies[i].State = state
					replies[i].NextTimerNS = next
				}
				return nil
			})
		})
		if err == nil {
			err = finishErr
		}
	}
	replies[0].Events = s.events[s.emitted:]
	s.emitted = len(s.events)
	log := s.ctx.Scheduler.Log()
	n := len(log.Decisions)
	log.Decisions = log.Decisions[min(s.reported, n):]
	s.reported = n
	forced := log.Forced
	log.Forced -= min(log.Forced, s.forced)
	s.forced = forced
	replies[0].Runtime = log
	if err != nil {
		failure := failureReply(err)
		for i := range replies {
			replies[i].Error = failure
			replies[i].Result = nil
			replies[i].Commands = nil
		}
	} else {
		replies[0].Labels = s.labels
	}
	return replies
}
