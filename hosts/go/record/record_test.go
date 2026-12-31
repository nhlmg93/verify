package record_test

import (
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/hosts/go/record"
)

const mime = "application/vnd.tear.frame-series+jsonl"

func solid(w, h int, c color.Color) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	return img
}

func readIndex(t *testing.T, dir string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "frames.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("invalid index line %q: %v", line, err)
		}
		lines = append(lines, entry)
	}
	return lines
}

func readArtifacts(t *testing.T, dir string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "artifacts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestCaptureWritesValidFrameSeries(t *testing.T) {
	dir := t.TempDir()
	rec := record.New(dir, "web")
	if err := rec.Capture(1_767_225_600_000_000_000, solid(3, 2, color.RGBA{R: 255, A: 255}), "boot"); err != nil {
		t.Fatal(err)
	}
	if err := rec.Capture(1_767_225_601_000_000_000, solid(2, 4, color.RGBA{G: 255, A: 255}), ""); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	lines := readIndex(t, dir)
	if len(lines) != 2 {
		t.Fatalf("got %d index lines, want 2", len(lines))
	}
	first := lines[0]
	if first["seq"] != float64(0) || first["tNs"] != "1767225600000000000" ||
		first["file"] != "frames/0000.png" || first["w"] != float64(3) ||
		first["h"] != float64(2) || first["label"] != "boot" {
		t.Fatalf("unexpected first index line: %#v", first)
	}
	second := lines[1]
	if second["seq"] != float64(1) || second["tNs"] != "1767225601000000000" ||
		second["file"] != "frames/0001.png" || second["w"] != float64(2) ||
		second["h"] != float64(4) {
		t.Fatalf("unexpected second index line: %#v", second)
	}
	if _, ok := second["label"]; ok {
		t.Fatalf("empty label should be omitted: %#v", second)
	}

	for i, want := range []struct {
		file string
		w, h int
		px   color.RGBA
	}{
		{"frames/0000.png", 3, 2, color.RGBA{R: 255, A: 255}},
		{"frames/0001.png", 2, 4, color.RGBA{G: 255, A: 255}},
	} {
		f, err := os.Open(filepath.Join(dir, want.file))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if img.Bounds().Dx() != want.w || img.Bounds().Dy() != want.h {
			t.Fatalf("frame %d size %v, want %dx%d", i, img.Bounds(), want.w, want.h)
		}
		r, g, b, a := img.At(0, 0).RGBA()
		if uint8(r>>8) != want.px.R || uint8(g>>8) != want.px.G || uint8(b>>8) != want.px.B || uint8(a>>8) != want.px.A {
			t.Fatalf("frame %d pixel %v, want %v", i, img.At(0, 0), want.px)
		}
	}

	artifacts := readArtifacts(t, dir)
	if len(artifacts) != 1 {
		t.Fatalf("got %d artifacts, want 1", len(artifacts))
	}
	entry := artifacts[0]
	if entry["node"] != "web" || entry["kind"] != "frame-series" ||
		entry["mime"] != mime || entry["path"] != "frames.jsonl" {
		t.Fatalf("unexpected artifact entry: %#v", entry)
	}
	meta := entry["meta"].(map[string]any)
	if meta["width"] != float64(3) || meta["height"] != float64(4) || meta["frames"] != float64(2) {
		t.Fatalf("unexpected meta: %#v", meta)
	}
}

func TestCaptureWritesImmediatelyAndManyFrames(t *testing.T) {
	dir := t.TempDir()
	rec := record.New(dir, "app")
	if err := rec.Capture(1, solid(1, 1, color.Black), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "frames", "0000.png")); err != nil {
		t.Fatalf("frame was not written during Capture: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "artifacts.json")); err != nil {
		t.Fatalf("declaration was not written during Capture: %v", err)
	}
	for i := 1; i < 105; i++ {
		if err := rec.Capture(uint64(i), solid(1, 1, color.White), ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	lines := readIndex(t, dir)
	if len(lines) != 105 {
		t.Fatalf("got %d lines, want 105", len(lines))
	}
	if lines[104]["file"] != "frames/0104.png" {
		t.Fatalf("unexpected last file: %#v", lines[104])
	}
	if _, err := os.Stat(filepath.Join(dir, "frames", "0104.png")); err != nil {
		t.Fatal(err)
	}
	meta := readArtifacts(t, dir)[0]["meta"].(map[string]any)
	if meta["frames"] != float64(105) {
		t.Fatalf("unexpected frame count: %#v", meta)
	}
}

func TestDisabledCaptureIsNoOp(t *testing.T) {
	rec := record.New("", "node")
	if err := rec.Capture(1, solid(2, 2, color.Black), "../../escape"); err != nil {
		t.Fatal(err)
	}
	if err := rec.Capture(1, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCraftedNodeAndLabelCannotEscapeDirectory(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "rec")
	node := "../../escape\nnode"
	label := "../../outside.txt"
	rec := record.New(dir, node)
	if err := rec.Capture(42, solid(2, 2, color.Black), label); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "rec" {
		t.Fatalf("recording escaped its directory: %#v", entries)
	}
	if _, err := os.Stat(filepath.Join(parent, "outside.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("crafted label created a file outside the directory: %v", err)
	}
	lines := readIndex(t, dir)
	if lines[0]["file"] != "frames/0000.png" || lines[0]["label"] != label {
		t.Fatalf("unexpected index metadata: %#v", lines[0])
	}
	artifacts := readArtifacts(t, dir)
	if artifacts[0]["node"] != node || artifacts[0]["path"] != "frames.jsonl" {
		t.Fatalf("unexpected node metadata: %#v", artifacts[0])
	}
}

func TestContinuesSeriesAndPreservesOtherArtifacts(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "frames"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "frames", "0000.png"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	priorIndex := `{"seq":0,"tNs":"5","file":"frames/0000.png","w":2,"h":2,"label":"old"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "frames.jsonl"), []byte(priorIndex), 0o644); err != nil {
		t.Fatal(err)
	}
	priorArtifacts := `[
  {"node":"other","kind":"log","path":"notes.txt","extra":{"k":1}},
  {"node":"old","kind":"frame-series","mime":"m","path":"frames.jsonl","meta":{"width":2,"height":2,"frames":1}},
  {"node":"image","kind":"image","path":"frames/0000.png"}
]
`
	if err := os.WriteFile(filepath.Join(dir, "artifacts.json"), []byte(priorArtifacts), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := record.New(dir, "app")
	if err := rec.Capture(7, solid(3, 4, color.White), "new"); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(filepath.Join(dir, "frames", "0000.png"))
	if err != nil || string(blob) != "keep" {
		t.Fatalf("existing frame was clobbered: %q, %v", blob, err)
	}
	notes, err := os.ReadFile(filepath.Join(dir, "notes.txt"))
	if err != nil || string(notes) != "notes" {
		t.Fatalf("unrelated file was clobbered: %q, %v", notes, err)
	}
	lines := readIndex(t, dir)
	if len(lines) != 2 || lines[1]["seq"] != float64(1) || lines[1]["file"] != "frames/0001.png" {
		t.Fatalf("series did not continue: %#v", lines)
	}
	artifacts := readArtifacts(t, dir)
	if len(artifacts) != 3 {
		t.Fatalf("got %d artifacts, want 3: %#v", len(artifacts), artifacts)
	}
	if artifacts[0]["path"] != "notes.txt" || artifacts[0]["kind"] != "log" {
		t.Fatalf("other artifact lost: %#v", artifacts[0])
	}
	if artifacts[1]["path"] != "frames/0000.png" || artifacts[1]["kind"] != "image" {
		t.Fatalf("other frame artifact lost: %#v", artifacts[1])
	}
	ours := artifacts[2]
	if ours["node"] != "app" || ours["path"] != "frames.jsonl" {
		t.Fatalf("wrong series entry: %#v", ours)
	}
	meta := ours["meta"].(map[string]any)
	if meta["width"] != float64(3) || meta["height"] != float64(4) || meta["frames"] != float64(2) {
		t.Fatalf("unexpected continued meta: %#v", meta)
	}
}

func TestCorruptExistingFilesReturnErrorsWithoutClobbering(t *testing.T) {
	cases := []struct {
		name string
		path string
		data string
	}{
		{"corrupt index", "frames.jsonl", `{"seq":0`},
		{"missing index field", "frames.jsonl", `{"seq":0,"tNs":"1","file":"frames/0000.png","w":1}` + "\n"},
		{"bad index time", "frames.jsonl", `{"seq":0,"tNs":"x","file":"frames/0000.png","w":1,"h":1}` + "\n"},
		{"corrupt artifacts", "artifacts.json", `{"not":"an array"}`},
		{"broken artifacts json", "artifacts.json", `[`},
		{"non-object artifact", "artifacts.json", `[1]`},
		{"bad artifact path", "artifacts.json", `[{"path":3}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, tc.path)
			if err := os.WriteFile(target, []byte(tc.data), 0o644); err != nil {
				t.Fatal(err)
			}
			rec := record.New(dir, "app")
			err := rec.Capture(1, solid(1, 1, color.Black), "x")
			if err == nil {
				t.Fatal("expected Capture to fail")
			}
			if !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("error should name %s: %v", tc.path, err)
			}
			got, readErr := os.ReadFile(target)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(got) != tc.data {
				t.Fatalf("corrupt file was modified: %q", got)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "frames", "0000.png")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("frame was written after failure: %v", statErr)
			}
			if err := rec.Close(); err == nil {
				t.Fatal("expected Close to report the same corrupt path")
			}
		})
	}
}

func TestInvalidPathsAndFramesReturnErrors(t *testing.T) {
	t.Run("record dir is a file", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "not-a-dir")
		if err := os.WriteFile(dir, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := record.New(dir, "app")
		if err := rec.Capture(1, solid(1, 1, color.Black), ""); err == nil || !strings.Contains(err.Error(), dir) {
			t.Fatalf("expected path error naming %s, got %v", dir, err)
		}
		if err := rec.Close(); err == nil || !strings.Contains(err.Error(), dir) {
			t.Fatalf("expected Close path error naming %s, got %v", dir, err)
		}
	})

	t.Run("record dir parent is a file", func(t *testing.T) {
		parent := t.TempDir()
		blocker := filepath.Join(parent, "blocker")
		if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(blocker, "rec")
		rec := record.New(dir, "app")
		if err := rec.Capture(1, solid(1, 1, color.Black), ""); err == nil {
			t.Fatal("expected Capture to fail")
		}
		if err := rec.Close(); err == nil {
			t.Fatal("expected Close to fail")
		}
	})

	t.Run("nil and empty frames", func(t *testing.T) {
		dir := t.TempDir()
		rec := record.New(dir, "app")
		if err := rec.Capture(1, nil, ""); err == nil {
			t.Fatal("expected nil frame error")
		}
		if err := rec.Capture(1, image.NewRGBA(image.Rect(0, 0, 0, 0)), ""); err == nil {
			t.Fatal("expected empty frame error")
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("invalid frames wrote files: %#v, %v", entries, err)
		}
		if err := rec.Close(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("frames path is a file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "frames"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := record.New(dir, "app")
		if err := rec.Capture(1, solid(1, 1, color.Black), ""); err == nil {
			t.Fatal("expected error when frames is not a directory")
		}
	})

	for _, tc := range []struct{ name, file string }{
		{"index is a directory", "frames.jsonl"},
		{"artifacts is a directory", "artifacts.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, tc.file), 0o755); err != nil {
				t.Fatal(err)
			}
			rec := record.New(dir, "app")
			if err := rec.Capture(1, solid(1, 1, color.Black), ""); err == nil || !strings.Contains(err.Error(), tc.file) {
				t.Fatalf("expected error naming %s, got %v", tc.file, err)
			}
		})
	}
}

func TestSymlinksAreRefused(t *testing.T) {
	outside := t.TempDir()
	for _, tc := range []struct {
		name  string
		setup func(dir string) error
	}{
		{
			"index symlink",
			func(dir string) error {
				if err := os.WriteFile(filepath.Join(outside, "frames.jsonl"), []byte("outside"), 0o644); err != nil {
					return err
				}
				return os.Symlink(filepath.Join(outside, "frames.jsonl"), filepath.Join(dir, "frames.jsonl"))
			},
		},
		{
			"artifacts symlink",
			func(dir string) error {
				if err := os.WriteFile(filepath.Join(outside, "artifacts.json"), []byte("[]"), 0o644); err != nil {
					return err
				}
				return os.Symlink(filepath.Join(outside, "artifacts.json"), filepath.Join(dir, "artifacts.json"))
			},
		},
		{
			"frames dir symlink",
			func(dir string) error {
				return os.Symlink(outside, filepath.Join(dir, "frames"))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := tc.setup(dir); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			rec := record.New(dir, "app")
			if err := rec.Capture(1, solid(1, 1, color.Black), ""); err == nil {
				t.Fatal("expected symlink to be refused")
			}
			if entries, err := os.ReadDir(outside); err == nil && len(entries) != 0 {
				for _, e := range entries {
					if e.Name() == "0000.png" || e.Name() == "artifacts.json.tmp" {
						t.Fatalf("wrote through symlink: %s", e.Name())
					}
				}
			}
		})
	}
}

func TestCaptureAfterCloseFails(t *testing.T) {
	dir := t.TempDir()
	rec := record.New(dir, "app")
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("second Close should be nil: %v", err)
	}
	if err := rec.Capture(1, solid(1, 1, color.Black), ""); err == nil {
		t.Fatal("expected Capture after Close to fail")
	}
}
