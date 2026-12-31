package pbt

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

// Pre-Go 1.24 test binaries can have empty build info. Use the package of
// the test function on the stack instead. This works with test helpers,
// -trimpath and TestMain changing the working directory.
func testPackage() string {
	var pcs [64]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var name string
	for {
		f, more := frames.Next()
		if f.Function == "testing.tRunner" || !more {
			break
		}
		if f.Function != "" {
			name = f.Function
		}
	}
	lastSlash := strings.LastIndexByte(name, '/') + 1
	if dot := strings.IndexByte(name[lastSlash:], '.'); dot >= 0 {
		return name[:lastSlash+dot]
	}
	return name
}

func packageFailureDir(dir, id string) string {
	if dir == "" {
		dir = ".tear-failures"
	}
	return filepath.Join(dir, fmt.Sprintf("go-%x", sha256.Sum256([]byte(id))))
}

// Go also evaluates ancestors of a -run match, and descendants when the
// parent is selected. Defer a missing-child error until its parent finishes.
type otherTestLevel struct{ token, name string }

func (e otherTestLevel) Error() string { return "pbt: replay belongs to " + e.name }

func replayLevel(token, testID string) error {
	tape, err := core.DecodeToken(token)
	if err != nil || tape.Identity == nil {
		return nil
	}
	name := tape.Identity.Name
	if strings.HasPrefix(testID, name+"/") || strings.HasPrefix(name, testID+"/") {
		return otherTestLevel{token, name}
	}
	return nil
}

// Leave room for the rest of the environment and Linux's per-string limit.
const maxInlineToken = 32 * 1024

func replayEnvironment() (string, error) {
	token, path := runEnv("PBT_REPLAY"), os.Getenv("PBT_REPLAY_FILE")
	if path == "" {
		return token, nil
	}
	if token != "" {
		return "", errors.New("pbt: set either PBT_REPLAY or PBT_REPLAY_FILE, not both")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("pbt: PBT_REPLAY_FILE: %w", err)
	}
	if token = strings.TrimSpace(string(data)); token == "" {
		return "", errors.New("pbt: empty PBT_REPLAY_FILE")
	}
	return token, nil
}

// Store oversized tokens separately from the JSONL failure cache: replays
// need a stable file even after the original failure has been pruned.
func (f *Failure[V]) prepareReplay(storePath string) error {
	if len(f.Token) <= maxInlineToken || storePath == "" {
		return nil
	}
	dir := filepath.Dir(storePath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".replay-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(f.Token + "\n")
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	path := filepath.Join(dir, fmt.Sprintf("%x.token", sha256.Sum256([]byte(f.Token))))
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	f.replayPath = path
	return nil
}
