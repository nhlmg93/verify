package pbt

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

// One store per property run. The core may load again just before a merge
// or prune; its SaveFailures describes the result relative to that last load.
type failureStore struct {
	path   string
	testID string

	mu       sync.Mutex
	snapshot []core.FailureEntry
}

func newFailureStore(dir, testID string) *failureStore {
	if dir == "none" {
		return &failureStore{}
	}
	if dir == "" {
		dir = ".tear-failures" // go test runs in the package directory.
	}
	return &failureStore{path: filepath.Join(dir, core.SanitizeTestID(testID)+".jsonl"), testID: testID}
}

// The JSONL schema (§8.1) uses "operator", not core.Origin's "operatorPath".
// Required fields distinguish absent/null values from false and empty strings.
type failureJSON struct {
	Flaky  *bool `json:"flaky"`
	Origin struct {
		Operator *string `json:"operator"`
		Property *string `json:"property"`
		Verdict  *string `json:"verdict"`
	} `json:"origin"`
	RecordedAt *string `json:"recordedAt"`
	TestID     *string `json:"testId"`
	Token      *string `json:"token"`
	Version    int     `json:"v"`

	// TypeScript scopes are not owned by a Go run, even for the same ID.
	TestFile     json.RawMessage `json:"testFile,omitempty"`
	DescribePath json.RawMessage `json:"describePath,omitempty"`
}

func failureRecord(e core.FailureEntry) failureJSON {
	r := failureJSON{Version: 1, TestID: &e.TestID, Token: &e.Token, Flaky: &e.Flaky, RecordedAt: &e.RecordedAt}
	r.Origin.Property = &e.Origin.Property
	r.Origin.Operator = &e.Origin.OperatorPath
	r.Origin.Verdict = &e.Origin.Verdict
	return r
}

type failureLine struct {
	core.FailureEntry
	raw    []byte // Preserve unknown fields, whitespace and CRLF on untouched rows.
	scoped bool
}

func readFailureLines(path string) ([]failureLine, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lines []failureLine
	// Split bytes before decoding: one broken line must not invalidate its
	// neighbors, and a replay token can exceed bufio.Scanner's 64 KiB limit.
	for len(data) > 0 {
		var raw []byte
		raw, data, _ = bytes.Cut(data, []byte{'\n'})
		var r failureJSON
		if !utf8.Valid(raw) || json.Unmarshal(raw, &r) != nil || r.Version != 1 ||
			r.TestID == nil || r.Token == nil || r.Flaky == nil || r.RecordedAt == nil ||
			r.Origin.Property == nil || r.Origin.Operator == nil || r.Origin.Verdict == nil {
			continue
		}
		lines = append(lines, failureLine{
			FailureEntry: core.FailureEntry{
				TestID: *r.TestID, Token: *r.Token, Flaky: *r.Flaky, RecordedAt: *r.RecordedAt,
				Origin: core.Origin{Property: *r.Origin.Property, OperatorPath: *r.Origin.Operator, Verdict: *r.Origin.Verdict},
			},
			raw: raw, scoped: r.TestFile != nil || r.DescribePath != nil,
		})
	}
	return lines, nil
}

func (s *failureStore) load() ([]core.FailureEntry, error) {
	if s.path == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lines, err := readFailureLines(s.path)
	if err != nil {
		return nil, err
	}
	entries := make([]core.FailureEntry, 0, len(lines)) // nil would disable persistence.
	for _, line := range lines {
		if line.TestID == s.testID && !line.scoped {
			entries = append(entries, line.FailureEntry)
		}
	}
	s.snapshot = slices.Clone(entries)
	return entries, nil
}

func (s *failureStore) save(entries []core.FailureEntry) (*string, error) {
	if s.path == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Dir(s.path)
	if len(entries) != 0 {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	// Lock the directory, not the inode we're about to replace or unlink.
	// Close releases flock even if the writer exits. Never lock across trials.
	lock, err := os.Open(dir)
	if len(entries) == 0 && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return nil, &os.PathError{Op: "flock", Path: dir, Err: err}
	}
	latest, err := readFailureLines(s.path)
	if err != nil {
		return nil, err // Never overwrite a file we couldn't read.
	}
	lines, saved := s.reconcile(latest, entries)
	if saved || len(lines) != len(latest) {
		if err := writeFailureLines(s.path, lines); err != nil {
			return nil, err
		}
	}
	s.snapshot = slices.Clone(entries)
	if !saved {
		return nil, nil
	}
	path := s.path
	return &path, nil
}

// Apply only the core's changes. An unchanged row may have been removed by
// another run, and a prune must not remove a replacement it never replayed.
func (s *failureStore) reconcile(latest []failureLine, entries []core.FailureEntry) ([]failureLine, bool) {
	removed := make(map[core.FailureEntry]int)
	for _, old := range s.snapshot {
		removed[old]++
	}
	var updates []core.FailureEntry
	for _, e := range entries {
		if e.TestID != s.testID {
			continue
		}
		if removed[e] > 0 {
			removed[e]--
		} else {
			updates = append(updates, e)
		}
	}

	kept := latest[:0]
	byOrigin := make(map[core.Origin]int)
	for _, line := range latest {
		if line.TestID == s.testID && !line.scoped {
			if removed[line.FailureEntry] > 0 {
				removed[line.FailureEntry]--
				continue
			}
			byOrigin[line.Origin] = len(kept)
		}
		kept = append(kept, line)
	}
	for _, e := range updates {
		if i, ok := byOrigin[e.Origin]; !ok {
			byOrigin[e.Origin] = len(kept)
			kept = append(kept, failureLine{FailureEntry: e})
		} else if e.Flaky || simplerFailureToken(e.Token, kept[i].Token) {
			kept[i] = failureLine{FailureEntry: e}
		}
	}
	// Don't report a saved path if only other runs' witnesses survived.
	for _, e := range entries {
		if i, ok := byOrigin[e.Origin]; ok && kept[i].FailureEntry == e {
			return kept, true
		}
	}
	return kept, false
}

// Only concurrent witnesses for the same origin need a tie-break (§6.1).
// Replaying into the full uint64 domain toward zero gives the core's rank.
func simplerFailureToken(candidate, current string) bool {
	if candidate == current {
		return false
	}
	a, err := core.DecodeToken(candidate)
	if err != nil {
		return false
	}
	b, err := core.DecodeToken(current)
	if err != nil {
		return true
	}
	if len(a.Words) != len(b.Words) {
		return len(a.Words) < len(b.Words)
	}
	for i := 0; i < len(a.Words); i += 3 {
		x := core.Clamp(a.Words[i], a.Words[i+1], a.Words[i+2], 0, 0)
		y := core.Clamp(b.Words[i], b.Words[i+1], b.Words[i+2], 0, 0)
		if x != y {
			return x < y
		}
	}
	return false
}

func writeFailureLines(path string, lines []failureLine) error {
	if len(lines) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	slices.SortStableFunc(lines, func(a, b failureLine) int {
		return cmp.Or(cmp.Compare(a.Origin.Property, b.Origin.Property),
			cmp.Compare(a.Origin.OperatorPath, b.Origin.OperatorPath),
			cmp.Compare(a.Origin.Verdict, b.Origin.Verdict), cmp.Compare(a.TestID, b.TestID))
	})
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	for _, line := range lines {
		if line.raw != nil {
			data.Write(line.raw)
			data.WriteByte('\n')
		} else if err := encoder.Encode(failureRecord(line.FailureEntry)); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tear-failures-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data.Bytes())
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
