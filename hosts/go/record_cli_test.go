package host_test

import (
	"encoding/json"
	"image"
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nhlmg93/verify/hosts/go"
	"github.com/nhlmg93/verify/hosts/go/record"
)

// Exercise the same recorded PNG artifacts consumed by the native viewer.
func TestHostRecordingInViewer(t *testing.T) {
	cli := localCheckCLI(t)
	t.Setenv("TEAR_BIN", cli)
	child := os.Getenv("TEAR_CHANNEL_FDS") != "" || os.Getenv("TEAR_CHANNEL_ADDR") != ""
	dir := t.TempDir()
	model := echoTest(func(ctx *host.Context, trial *host.Trial) {
		recorder := record.New(ctx.RecordDir, "echo")
		trial.Close = recorder.Close
		trial.Choices = func(w *host.World) ([]host.Choice, error) { return []host.Choice{host.Exact(1)}, nil }
		trial.Act = host.Act(func(w *host.World, v int) error {
			if ctx.RecordDir != "" {
				screen := image.NewRGBA(image.Rect(0, 0, 12, 8))
				screen.Set(0, 0, color.White)
				if err := recorder.Capture(w.Clock.NowNS(), screen, "echo"); err != nil {
					return err
				}
			}
			return w.Send("echo", v)
		})
	})
	host.Check(t, model, "--runs", "1", "--max-steps", "1", "--record", dir)
	// The host child only serves the model. The runner writes its manifest
	// after that child's close reply, so inspect it in the parent alone.
	if child {
		return
	}
	out, err := exec.Command(cli, "view", dir, "--info").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "frame-series echo: 1 frame") {
		t.Fatalf("viewer: %v\n%s", err, out)
	}
	body, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil || !json.Valid(body) {
		t.Fatalf("manifest: %v", err)
	}
}
