package pbt

import (
	"strconv"
	"testing"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

func TestGeneratorPRNGFixtures(t *testing.T) {
	var vectors struct {
		Cases []struct {
			ID, Op           string
			Index            uint64 `json:"index,string"`
			StreamTag        uint64 `json:"streamTag,string"`
			ExpectedU64      uint64 `json:"expectedU64,string"`
			Value            uint64 `json:"value,string"`
			ShrinkToward     uint64 `json:"shrinkToward,string"`
			ExpectedRank     uint64 `json:"expectedRank,string"`
			Seed             uint64 `json:"seed,string"`
			Width            uint64 `json:"width,string"`
			Count            int
			P                float64
			Weights          []uint32
			ExpectedU64s     []string
			ExpectedBools    []bool
			ExpectedIndices  []int
			ExpectedEndState uint64 `json:"expectedEndState,string"`
		}
	}
	readGeneratorFixture(t, "fixtures/prng/vectors.json", &vectors)
	if len(vectors.Cases) == 0 {
		t.Fatal("no PRNG cases")
	}
	for _, tc := range vectors.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			switch tc.Op {
			case "atom_rank":
				if got := core.Rank(tc.Value, tc.Width, tc.ShrinkToward); got != tc.ExpectedRank {
					t.Fatalf("rank %d, want %d", got, tc.ExpectedRank)
				}
				return
			case "derive_subseed":
				if got := core.DeriveSubseed(tc.Seed, tc.Index, tc.StreamTag); got != tc.ExpectedU64 {
					t.Fatalf("subseed %d, want %d", got, tc.ExpectedU64)
				}
				return
			}
			var total uint64
			for _, weight := range tc.Weights {
				total += uint64(weight)
			}
			r := prng{next: tc.Seed}
			for i := range tc.Count {
				switch tc.Op {
				case "sequence", "below":
					if v := r.below(tc.Width); strconv.FormatUint(v, 10) != tc.ExpectedU64s[i] {
						t.Fatalf("draw %d: got %d, want %s", i, v, tc.ExpectedU64s[i])
					}
				case "chance":
					if v := r.chance(tc.P); v != tc.ExpectedBools[i] {
						t.Fatalf("draw %d: got %t, want %t", i, v, tc.ExpectedBools[i])
					}
				case "weighted_index":
					if v := r.weightedIndex(tc.Weights, total); v != tc.ExpectedIndices[i] {
						t.Fatalf("draw %d: got %d, want %d", i, v, tc.ExpectedIndices[i])
					}
				default:
					t.Fatal(tc.Op)
				}
			}
			// The buffer may be ahead of the last consumed word. Compare the
			// next draw to a fresh stream starting at the specified end state.
			want, _ := core.Fill(tc.ExpectedEndState, 1)
			if got := r.word(); got != want[0] {
				t.Errorf("wrong stream position: next word %d, want %d", got, want[0])
			}
		})
	}
}

func TestGeneratorPrefetchAndFallback(t *testing.T) {
	words, next := core.Fill(123, 7)
	full, _ := core.Fill(123, 3000)
	explore := exploreSource(words, next)
	replay := replaySource([]uint64{42, 0, 0}, &next)
	if got := Uint64().Draw(replay); got != 42 {
		t.Fatalf("ignored replay prefix: %d", got)
	}
	g := Edges(Uint64(), false)
	for i, want := range full {
		if got := g.Draw(explore); got != want {
			t.Fatalf("prefetched stream at %d: got %d, want %d", i, got, want)
		}
		if i >= len(words) {
			if got := Uint64().Draw(replay); got != want {
				t.Fatalf("fallback stream at %d: got %d, want %d", i, got, want)
			}
		}
	}
}
