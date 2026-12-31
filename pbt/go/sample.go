package pbt

import (
	"fmt"
	"math"
	"slices"

	"github.com/nhlmg93/verify/pbt/go/internal/core"
)

// Sample contains one generated value, its standalone token and distinct labels.
type Sample[V any] struct {
	Value  V
	Token  string
	Labels []string
}

// Sample draws count values using the same trial seeds as a property run.
// It skips rejected draws, giving up after ten attempts per requested value.
func (g Gen[V]) Sample(seed uint64, count int) ([]Sample[V], error) {
	if count < 0 || count > math.MaxInt/10 {
		return nil, fmt.Errorf("pbt: invalid sample count %d", count)
	}
	const runIndex = 0x52554e5f53454544 // TAG_RUN_INDEX (RUN_SEED) in tear-pbt-core
	var samples []Sample[V]
	for attempt := 0; len(samples) < count; attempt++ {
		if attempt >= 10*count {
			return nil, fmt.Errorf("pbt: filtered too many samples: drew %d of %d in %d attempts", len(samples), count, attempt)
		}
		trialSeed := core.DeriveSubseed(seed, uint64(attempt), runIndex)
		v, src, err := drawTrial(g, core.Explore{Next: trialSeed}, nil)
		if err == errFiltered {
			continue
		}
		if err != nil {
			return nil, err
		}
		token, err := core.EncodeToken(trialSeed, "", nil, src.atoms, src.spans)
		if err != nil {
			return nil, err
		}
		sample := Sample[V]{Value: v, Token: token}
		seen := make(map[string]bool)
		for _, label := range src.labels {
			if !seen[label] {
				sample.Labels = append(sample.Labels, label)
				seen[label] = true
			}
		}
		samples = append(samples, sample)
	}
	return samples, nil
}

// Regenerate draws a sample or counterexample without running its property.
// It checks the choices, not the property identity or the generator's code.
func (g Gen[V]) Regenerate(token string) (V, error) {
	var zero V
	tape, err := core.DecodeToken(token)
	if err != nil {
		return zero, err
	}
	v, src, err := drawTrial(g, core.Replay{Words: tape.Words}, nil)
	if err != nil {
		return zero, err
	}
	if !slices.Equal(src.atoms, tape.Words) {
		return zero, fmt.Errorf("pbt: token does not match this generator's choices")
	}
	return v, nil
}
