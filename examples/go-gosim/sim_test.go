//go:build sim

package gosim_test

import (
	"os"
	"strconv"
	"testing"
)

// TestStaleUpdate applies two concurrent responses in arrival order. The
// default Gosim nominal schedule (every choice index 0) delivers the older
// response first, so the cached value ends at the newer generation. A
// different goroutine schedule can deliver the newer response first and let
// the stale response overwrite it. The planted bug disables the sequence
// check without changing any goroutines, channels, or choices.
func TestStaleUpdate(t *testing.T) {
	bug := os.Getenv("VERIFY_PLANT_BUG") == "1"
	// The optional generated input is the number of pending refreshes.
	// With only one, an older reply can't overwrite a newer one.
	pending := 2
	if input := os.Getenv("VERIFY_INPUT"); input != "" && input != "null" {
		n, err := strconv.Atoi(input)
		if err != nil || n < 1 || n > 64 {
			t.Fatalf("expected 1..64 pending requests, got %s", input)
		}
		pending = n
	}

	type response struct {
		seq   int
		value string
	}
	responses := make(chan response, pending)

	go func() {
		responses <- response{seq: pending, value: "new"}
	}()
	for i := 1; i < pending; i++ {
		responses <- response{seq: i, value: "old"}
	}

	var current response
	for range pending {
		next := <-responses
		if bug || next.seq >= current.seq {
			current = next
		}
	}
	if current.value != "new" {
		t.Fatal("stale update: older response overwrote newer value")
	}
}
