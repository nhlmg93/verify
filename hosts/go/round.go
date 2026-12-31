package host

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nhlmg93/verify/hosts/go/internal/wire"
)

// Round decodes the whole batch before starting any work. Return one reply
// per action in input order, even when completion order differs.
func Round[A, R any](f func([]A) ([]R, error)) func([]json.RawMessage) ([]any, error) {
	return func(raw []json.RawMessage) ([]any, error) {
		actions := make([]A, len(raw))
		for i := range raw {
			if err := json.Unmarshal(raw[i], &actions[i]); err != nil {
				return nil, err
			}
		}
		replies, err := f(actions)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(replies))
		for i := range replies {
			out[i] = replies[i]
		}
		return out, nil
	}
}

// Parallel overlaps a thread-safe handler using real goroutines. Their OS
// scheduling is not replayable. Use Round and Context.Scheduler for controlled
// interleavings instead. Waits for all handlers, even if one fails.
func Parallel[A, R any](f func(A) (R, error)) func([]json.RawMessage) ([]any, error) {
	return Round(func(actions []A) ([]R, error) {
		results := make([]R, len(actions))
		errs := make([]error, len(actions))
		var wg sync.WaitGroup
		for i := range actions {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = guard(func() error { v, err := f(actions[i]); results[i] = v; return err })
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return nil, err
			}
		}
		return results, nil
	})
}

func (s *session) actions(reqs []wire.Request, replies []wire.Reply) error {
	s.commands = nil
	s.sends = nil
	for i, request := range reqs {
		w := s.world("act")
		w.index = i
		if s.model.Act != nil {
			if err := s.model.Act(w, request.Action); err != nil {
				return err
			}
		}
		if w.err != nil {
			return w.err
		}
		replies[i].Result = json.RawMessage("null")
	}
	if len(reqs) > 1 && len(s.sends) > 0 && len(s.commands) > 0 {
		return fmt.Errorf("host: concurrent step cannot mix sends with service replies or clock changes")
	}
	// Consecutive sends execute in declaration order. A concurrent round
	// groups the sends by app, but never reorders the model's reply hooks.
	if len(reqs) == 1 {
		for i := range s.sends {
			if err := s.execute([]int{i}); err != nil {
				return err
			}
		}
	} else {
		groups := make(map[string][]int)
		var names []string
		for i, send := range s.sends {
			if len(groups[send.Host]) == 0 {
				names = append(names, send.Host)
			}
			groups[send.Host] = append(groups[send.Host], i)
		}
		for _, name := range names {
			if err := s.execute(groups[name]); err != nil {
				return err
			}
		}
	}
	counts := make([]int, len(reqs))
	for _, send := range s.sends {
		counts[send.index]++
		if counts[send.index] == 1 {
			replies[send.index].Result = send.result
		} else {
			replies[send.index].Result = json.RawMessage("null")
		}
	}
	replies[0].Commands = s.commands
	s.pending = append(s.pending, s.sends...)
	return nil
}

func (s *session) execute(indices []int) error {
	name := s.sends[indices[0]].Host
	app := s.model.Apps[name]
	if len(indices) == 1 || app.Round == nil {
		for _, i := range indices {
			result, err := app.Handle(s.sends[i].Action)
			if err != nil {
				return err
			}
			if s.sends[i].result, err = wire.Marshal(result); err != nil {
				return err
			}
		}
		return nil
	}
	raw := make([]json.RawMessage, len(indices))
	for i, k := range indices {
		raw[i] = s.sends[k].Action
	}
	results, err := app.Round(raw)
	if err != nil {
		return err
	}
	if len(results) != len(indices) {
		return fmt.Errorf("host: %s returned %d replies for %d actions", name, len(results), len(indices))
	}
	for i, k := range indices {
		if s.sends[k].result, err = wire.Marshal(results[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) reportReplies() error {
	pending := s.pending
	s.pending = nil
	if s.model.Reply == nil {
		return nil
	}
	for _, send := range pending {
		w := s.world("reply")
		if err := s.model.Reply(w, send.Sent, send.result); err != nil {
			return fmt.Errorf("reply to %s (sent in step %d): %w", send.ID, send.Step, err)
		}
		if w.err != nil {
			return w.err
		}
	}
	return nil
}
