package pbt

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

func storeTestEntry(id, operator string) core.FailureEntry {
	return core.FailureEntry{
		TestID: id, Origin: core.Origin{Property: "default", OperatorPath: operator, Verdict: "assertionFailed"},
		Token: "tpbt2_VFBCVAIAAAAAAAAAAAMBAAH0A-kHAAAkDK43", RecordedAt: "2026-11-17T00:00:00Z",
	}
}

func checkStoredFailures(t *testing.T, store *failureStore, want ...core.FailureEntry) []core.FailureEntry {
	t.Helper()
	got, err := store.load()
	if err != nil || got == nil || !slices.Equal(got, want) {
		t.Fatalf("load: got %+v, %v; want %+v", got, err, want)
	}
	return got
}

func saveTestFailures(t *testing.T, store *failureStore, entries ...core.FailureEntry) {
	t.Helper()
	path, err := store.save(entries)
	if err != nil || (len(entries) > 0) != (path != nil) || path != nil && *path != store.path {
		t.Fatalf("save: path=%v, err=%v", path, err)
	}
}

func TestFailureStoreDisabledAndMissing(t *testing.T) {
	off := newFailureStore("none", "test")
	if got, err := off.load(); err != nil || got != nil {
		t.Fatalf("disabled load: %v, %v", got, err)
	}
	if path, err := off.save([]core.FailureEntry{storeTestEntry("test", "a")}); path != nil || err != nil {
		t.Fatalf("disabled save: %v, %v", path, err)
	}
	dir := filepath.Join(t.TempDir(), "nested", "db")
	store := newFailureStore(dir, "../test:  A___B/🙂")
	checkStoredFailures(t, store)
	saveTestFailures(t, store)
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty store created its directory: %v", err)
	}
	entry := storeTestEntry(store.testID, "a")
	entry.Token = "tpbt2_" + strings.Repeat("A", 1<<17)
	entry.Flaky = true
	saveTestFailures(t, store, entry)
	if store.path != filepath.Join(dir, "test_A_B.jsonl") {
		t.Fatal(store.path)
	}
	next := newFailureStore(dir, store.testID)
	checkStoredFailures(t, next, entry)
	saveTestFailures(t, next)
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("pruning the last entry left %v: %v", files, err)
	}
}

func TestFailureStoreSwiftJSONLAndSharedFile(t *testing.T) {
	dir := t.TempDir()
	store := newFailureStore(dir, "suite::case")
	const swift = `{"flaky":false,"origin":{"operator":"op","property":"default","verdict":"assertionFailed"},"recordedAt":"2026-11-17T00:00:00Z","testId":"suite::case","token":"tpbt2_VFBCVAIAAAAAAAAAAAMBAAH0A-kHAAAkDK43","v":1}`
	entry := storeTestEntry("suite::case", "op")
	foreign := "  " + strings.Replace(swift, "suite::case", "suite_case", 1) + "\t\r\n"
	scoped := strings.Replace(swift, `"v":1`, `"v":1,"testFile":null,"describePath":"suite"`, 1) + "\n"
	broken := "{\n" + strings.Replace(swift, "op\"", "\xff\"", 1) + "\n" + strings.Replace(swift, `"flaky":false,`, "", 1) + "\n"
	if err := os.WriteFile(store.path, []byte(foreign+broken+scoped+swift), 0600); err != nil {
		t.Fatal(err)
	}
	checkStoredFailures(t, store, entry)
	checkStoredFailures(t, newFailureStore(dir, "suite_case"), storeTestEntry("suite_case", "op"))
	saveTestFailures(t, store)
	if data, err := os.ReadFile(store.path); err != nil || string(data) != scoped+foreign {
		t.Fatalf("prune altered unrelated lines: %q, %v", data, err)
	}
	// The Go row is newly encoded, not merely the original Swift row copied back.
	saveTestFailures(t, store, entry)
	if data, err := os.ReadFile(store.path); err != nil || string(data) != scoped+swift+"\n"+foreign {
		t.Fatalf("wrong Swift JSONL or ordering: %q, %v", data, err)
	}
}

func TestFailureStoreStaleSnapshot(t *testing.T) {
	dir := t.TempDir()
	const id = "property"
	a, b, c := storeTestEntry(id, "a"), storeTestEntry(id, "b"), storeTestEntry(id, "c")
	writer := newFailureStore(dir, id)
	saveTestFailures(t, writer, c, b, a)
	stale := newFailureStore(dir, id)
	checkStoredFailures(t, stale, a, b, c)
	entries := checkStoredFailures(t, writer, a, b, c)
	// Replace b in place, prune a, keep c and add d. The loaded slice must
	// not alias the store's snapshot. A reader already open sees the old file.
	before, err := os.Open(writer.path)
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	entries[1].RecordedAt = "2026-12-01T00:00:00Z"
	d := storeTestEntry(id, "d")
	saveTestFailures(t, writer, entries[1], c, d)
	old, err := before.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if current, err := os.Stat(writer.path); err != nil || os.SameFile(old, current) {
		t.Fatalf("expected atomic replacement, got %v: %v", current, err)
	}
	// A stale writer keeps a (now gone), prunes b (now replaced) and c,
	// and adds e. Only c and e should change.
	e := storeTestEntry(id, "e")
	saveTestFailures(t, stale, a, e)
	checkStoredFailures(t, stale, entries[1], d, e)
	// The latest load, not the first load, is the basis of the next prune.
	checkStoredFailures(t, writer, entries[1], d, e)
	saveTestFailures(t, writer)
	if path, err := stale.save([]core.FailureEntry{entries[1], d, e}); err != nil || path != nil {
		t.Fatalf("reported a stale save: %v, %v", path, err)
	}
	checkStoredFailures(t, writer)
}

func TestFailureStoreConcurrentWitnesses(t *testing.T) {
	dir := t.TempDir()
	const id = "property"
	witness := func(words ...uint64) core.FailureEntry {
		e := storeTestEntry(id, "assertion")
		var err error
		e.Token, err = core.EncodeToken(17, id, nil, words, nil)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	// Rank (not raw value) breaks length ties: 6 is closer in rank to 5 than 4.
	best, worse, longer := witness(6, 10, 5), witness(4, 10, 5), witness(0, 10, 0, 0, 10, 0)
	flaky := longer
	flaky.Flaky = true
	cases := []struct{ candidate, want core.FailureEntry }{
		{longer, longer}, {worse, worse}, {best, best}, {worse, best}, {flaky, flaky},
	}
	stores := make([]*failureStore, len(cases))
	for i := range stores {
		stores[i] = newFailureStore(dir, id)
		checkStoredFailures(t, stores[i])
	}
	for i, tc := range cases {
		path, err := stores[i].save([]core.FailureEntry{tc.candidate})
		if err != nil || (path != nil) != (tc.candidate == tc.want) {
			t.Fatalf("witness %d: got path=%v, err=%v", i, path, err)
		}
		checkStoredFailures(t, newFailureStore(dir, id), tc.want)
	}
}

func TestFailureStoreConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	ids := []string{"suite::case", "suite_case"}
	var expected [2][]core.FailureEntry
	t.Run("writers", func(t *testing.T) {
		for i := range 24 {
			e := storeTestEntry(ids[i%2], fmt.Sprintf("op%02d", i))
			expected[i%2] = append(expected[i%2], e)
			t.Run(e.Origin.OperatorPath, func(t *testing.T) {
				store := newFailureStore(dir, e.TestID)
				checkStoredFailures(t, store)
				t.Parallel() // All loads precede the first write.
				saveTestFailures(t, store, e)
			})
		}
	})
	for i, id := range ids {
		checkStoredFailures(t, newFailureStore(dir, id), expected[i]...)
	}
}

func TestFailureStoreCrossProcess(t *testing.T) {
	const id = "test"
	a, b := storeTestEntry(id, "a"), storeTestEntry(id, "b")
	if os.Getenv("TEAR_STORE_CHILD") == "1" {
		store := newFailureStore("", id)
		checkStoredFailures(t, store, a)
		saveTestFailures(t, store, b)
		return
	}
	cwd := t.TempDir()
	store := newFailureStore(filepath.Join(cwd, ".tear-failures"), id)
	saveTestFailures(t, store, a)
	checkStoredFailures(t, store, a)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFailureStoreCrossProcess$", "-test.timeout=15s")
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "TEAR_STORE_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	saveTestFailures(t, store)
	checkStoredFailures(t, store, b)
}

func TestFailureStoreIOErrors(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	store := newFailureStore(blocker, "test")
	if got, err := store.load(); got != nil || err == nil {
		t.Fatalf("load hid ENOTDIR: %v, %v", got, err)
	}
	for _, entries := range [][]core.FailureEntry{nil, {storeTestEntry("test", "op")}} {
		if path, err := store.save(entries); path != nil || err == nil {
			t.Fatalf("save hid ENOTDIR: %v, %v", path, err)
		}
	}
}

func TestFailureStorePermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses mode bits")
	}
	dir := t.TempDir()
	store := newFailureStore(dir, "test")
	e := storeTestEntry("test", "op")
	saveTestFailures(t, store, e)
	chmod := func(path string, mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	denied := func(entries ...core.FailureEntry) {
		t.Helper()
		if path, err := store.save(entries); path != nil || !errors.Is(err, os.ErrPermission) {
			t.Fatalf("save: %v, %v; want permission error", path, err)
		}
	}
	chmod(store.path, 0)
	if got, err := store.load(); got != nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("load: %v, %v; want permission error", got, err)
	}
	denied(storeTestEntry("test", "replacement")) // Never replace an unreadable file.
	chmod(store.path, 0600)
	checkStoredFailures(t, store, e)
	chmod(dir, 0500)
	defer chmod(dir, 0700)
	denied(storeTestEntry("test", "replacement"))
	denied()
	checkStoredFailures(t, store, e)
}
