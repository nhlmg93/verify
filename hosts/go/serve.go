package host

import (
	"errors"
	"fmt"
	"io"

	"github.com/nhlmg93/verify/hosts/go/internal/channel"
	"github.com/nhlmg93/verify/hosts/go/internal/wire"
)

// Serve runs tests on the channel selected by Tear, or stdin/stdout when
// launched manually. It returns nil when Tear closes the connection.
func Serve(tests ...Test) error {
	conn, err := channel.Open()
	if err != nil {
		return err
	}
	defer conn.Close()
	return serve(conn, tests)
}

// ConnectAndServe dials a local tear test --listen socket. Supply the run's
// token as printed by Tear. The connection is closed when Serve returns.
func ConnectAndServe(target, name, token string, tests ...Test) error {
	conn, err := channel.Dial(target, name, token)
	if err != nil {
		return err
	}
	defer conn.Close()
	return serve(conn, tests)
}

// ServeOn borrows a v4 JSON-lines channel. The caller owns both streams.
func ServeOn(in io.Reader, out io.Writer, tests ...Test) error {
	return serve(channel.New(in, out), tests)
}

type server struct {
	tests       []Test
	description []byte
	active      *session
	round       []wire.Request
	expected    int
}

func serve(conn *channel.Conn, tests []Test) (err error) {
	desc, err := describe(tests)
	if err != nil {
		return err
	}
	s := server{tests: tests, description: desc}
	defer func() {
		if s.active != nil {
			err = errors.Join(err, s.active.close())
		}
	}()
	for {
		line, e := conn.ReadFrame()
		if errors.Is(e, io.EOF) {
			if len(s.round) > 0 {
				return fmt.Errorf("host: EOF during a round of %d actions", s.expected)
			}
			return nil
		}
		if e != nil {
			return e
		}
		req, decodeErr := wire.Decode(line)
		if decodeErr != nil && req.ID == 0 {
			return decodeErr
		}
		var replies []wire.Reply
		if decodeErr != nil {
			s.round = nil
			replies = reject(req, "protocol", "%v", decodeErr)
		} else {
			replies = s.dispatch(req)
		}
		for _, r := range replies {
			frame, e := wire.Encode(r)
			if e != nil {
				frame, e = wire.Encode(wire.Reply{ID: r.ID, Error: &wire.HostError{Kind: "protocol", Message: e.Error()}})
				if e != nil {
					return e
				}
			}
			if e = conn.WriteFrame(frame); e != nil {
				return e
			}
		}
	}
}

func reject(r wire.Request, kind, format string, args ...any) []wire.Reply {
	return []wire.Reply{{ID: r.ID, Error: failureReply(problem(kind, format, args...))}}
}

func (s *server) dispatch(r wire.Request) []wire.Reply {
	if len(s.round) > 0 && r.Op != "act" {
		got := len(s.round)
		s.round = nil
		if r.Op == "close" {
			_ = s.active.close()
			s.active = nil
		}
		return reject(r, "protocol", "a round of %d acts got only %d before %s", s.expected, got, r.Op)
	}
	switch r.Op {
	case "describe":
		return []wire.Reply{{ID: r.ID, Result: s.description}}
	case "open":
		if s.active != nil {
			return reject(r, "protocol", "trial already open")
		}
		if len(r.Nodes) != 1 || r.Nodes[0] == "" {
			return reject(r, "unknown-node", "open needs exactly one node")
		}
		for _, test := range s.tests {
			if test.ID == r.Test || (r.Test == "" && len(s.tests) == 1) {
				trial := &session{test: test, node: r.Nodes[0]}
				result := trial.handle([]wire.Request{r})
				if result[0].Error == nil {
					s.active = trial
				} else {
					_ = trial.close()
				}
				return result
			}
		}
		return reject(r, "protocol", "no unique test for %q", r.Test)
	}
	if s.active == nil {
		return reject(r, "not-open", "%s outside a trial", r.Op)
	}
	if r.Node != "" && r.Node != s.active.node {
		s.round = nil
		return reject(r, "unknown-node", "no node %q", r.Node)
	}
	if r.Op == "close" {
		trial := s.active
		s.active = nil
		return []wire.Reply{{ID: r.ID, Error: failureReply(trial.close())}}
	}
	if r.Op == "act" {
		if len(s.round) == 0 {
			s.expected = 1
			if r.Runtime != nil && r.Runtime.Calls > 1 {
				s.expected = r.Runtime.Calls
			}
			if s.expected > 1 && uint64(s.expected) > uint64(s.active.test.Concurrency) {
				return reject(r, "protocol", "round of %d exceeds concurrency %d", s.expected, s.active.test.Concurrency)
			}
		}
		if s.expected > 1 {
			s.round = append(s.round, r)
			if len(s.round) < s.expected {
				return nil
			}
			batch := s.round
			s.round = nil
			return s.active.handle(batch)
		}
	}
	return s.active.handle([]wire.Request{r})
}
