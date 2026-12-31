# Verify + Gosim

This standalone module pins `github.com/chucklehead-dev/gosim v0.0.0-20261105185245-cc2b817ef945`. Use Go 1.27.x (minimum 1.27.3). Tested on Linux amd64 with Go 1.27.5.

From the **Verify checkout root**, run `bash hosts/go/gosim/check.sh` to build the adapter and translated test, discover the stale update, shrink it, replay the failure twice, confirm the fix, and test simulated time, TCP, disk and crash recovery. See the [Go simulation guide](../../web/book/src/content/docs/mbt/gosim.mdx) for individual commands.

## Tests

- `TestStaleUpdate` (`//go:build sim`): two concurrent responses to the same
  cached value. The default nominal schedule (every choice index 0) delivers
  the older response before the newer one, so the sequence check is not needed.
  A different goroutine schedule can deliver the newer response first and then
  let the older response overwrite it. With `VERIFY_PLANT_BUG=1` the sequence
  check is disabled without changing goroutines, channels, or choices;
  failures use `t.Fatal`.
- `TestGosimVirtualTime`, `TestGosimVirtualNet`,
  `TestGosimVirtualDiskCrashStates` (`//go:build sim`): short checks of Gosim's
  virtual clock, simulated TCP with a disconnect/reconnect choice between two machines, and virtual filesystem /
  disk-crash state enumeration, all without host traffic or host file writes.
- `TestStaleUpdateRemoteSchedules` and `TestVirtualGosimRemote`
  (`//go:build !sim`): drive the translated test binary through Gosim's
  `-metatest` protocol with a remote chooser. They check the planted bug passes
  under the all-zero nominal schedule, fails under a goroutine schedule that
  chooses the last runnable goroutine (`sched/n = n-1`), and the fixed path
  passes with the same non-default schedule and the same choice sequence.

## Run Gosim’s own checks without Tear

From this directory (`examples/go-gosim`):

```sh
go run github.com/chucklehead-dev/gosim/cmd/gosim@v0.0.0-20261105185245-cc2b817ef945 build-tests .
go test -v -count=1 .
go run github.com/chucklehead-dev/gosim/cmd/gosim@v0.0.0-20261105185245-cc2b817ef945 test -v .
```

`go test` runs the metatests against the translated binary built in `.gosim/`
(ignored by `.gitignore`); `gosim test` runs the `sim` tests directly.
