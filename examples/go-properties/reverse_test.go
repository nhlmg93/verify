package reverse_test

import (
	"os"
	"slices"
	"testing"

	pbt "github.com/nhlmg93/verify/pbt/go"
)

// Run with VERIFY_PLANT_BUG=1 to simulate a reverse function that forgot to
// do any work. The fixed version copies its input before reversing.
func TestReverse(t *testing.T) {
	broken := os.Getenv("VERIFY_PLANT_BUG") == "1"
	pbt.Check(t, pbt.Slice(pbt.IntRange(0, 50), 0, 16), func(trial *pbt.T, input []int) {
		got := slices.Clone(input)
		if !broken {
			slices.Reverse(got)
		}
		for i, value := range input {
			if got[len(got)-1-i] != value {
				trial.Fatalf("wrong element at index %d: reverse(%v) = %v", i, input, got)
			}
		}
	}, pbt.WithSeed(42))
}
