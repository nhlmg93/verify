package core

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestFillAndClamp(t *testing.T) {
	// prng_seq_0000 and atom_rank_0000 in pbt/spec/fixtures/prng/vectors.json.
	want := []uint64{16294208416658607535, 7960286522194355700, 487617019471545679,
		17909611376780542444, 1961750202426094747, 6038094601263162090,
		3207296026000306913, 14232521865600346940}
	a, state := Fill(0, 3)
	b, next := Fill(state, 5)
	if !slices.Equal(append(a, b...), want) || next != 17418742259747381416 {
		t.Fatalf("split stream: %v %v next=%d", a, b, next)
	}
	if words, state := Fill(next, 0); len(words) != 0 || state != next {
		t.Fatal("empty fill advanced")
	}
	if Clamp(0, 6, 4, 0, 0) != 5 || Clamp(0, 6, 4, 3, 0) != 2 {
		t.Fatal("rank not preserved or clamped")
	}
	if got := SanitizeTestID("../test:  A___B/🙂"); got != "test_A_B" {
		t.Fatal(got)
	}
}

func TestTokenFixtures(t *testing.T) {
	data, err := os.ReadFile("../../../spec/fixtures/tokens/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var suite struct {
		Cases []struct {
			ID, Token, ExpectedToken string
			Valid                    bool
			Decoded                  struct {
				Version  uint8
				Seed     uint64 `json:"seed,string"`
				Identity *struct{ ID string }
			}
		}
	}
	if err := json.Unmarshal(data, &suite); err != nil {
		t.Fatal(err)
	}
	if len(suite.Cases) == 0 {
		t.Fatal("no token fixtures")
	}
	for _, tc := range suite.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			if tc.ExpectedToken != "" {
				tc.Token = tc.ExpectedToken
			}
			got, err := DecodeToken(tc.Token)
			if (err == nil) != tc.Valid {
				t.Fatalf("valid=%v: %v", tc.Valid, err)
			}
			if !tc.Valid {
				return
			}
			if got.Reencoded != tc.Token {
				t.Errorf("re-encoded %s", got.Reencoded)
			}
			if want := tc.Decoded; want.Version != 0 {
				if want.Version != got.Version || want.Seed != got.Seed {
					t.Fatalf("metadata: %+v", got)
				}
				if (want.Identity == nil) != (got.Identity == nil) ||
					want.Identity != nil && hex.EncodeToString(got.Identity.ID[:]) != want.Identity.ID {
					t.Fatalf("identity: %+v", got.Identity)
				}
			}
			if got.Version == 2 {
				var name string
				var file *string
				if got.Identity != nil {
					name, file = got.Identity.Name, got.Identity.File
				}
				encoded, err := EncodeToken(got.Seed, name, file, got.Words, got.Spans)
				if err != nil || encoded != tc.Token {
					t.Fatalf("encoded %q: %v", encoded, err)
				}
			}
		})
	}
}

func TestTokenInvalidTape(t *testing.T) {
	for _, tc := range []struct {
		words  []uint64
		spans  []Span
		reason string
	}{
		{[]uint64{1}, nil, "triples"},
		{[]uint64{7, 7, 0}, nil, "invalid atom"},
		{nil, []Span{{Kind: 5}}, "SpanKind"},
		{nil, []Span{{End: 1}}, "invalid tape"},
	} {
		if _, err := EncodeToken(1, "", nil, tc.words, tc.spans); err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("wanted %q, got %v", tc.reason, err)
		}
	}
}

func TestThreadLocalBuffers(t *testing.T) {
	for i := range 16 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			name := fmt.Sprintf("test-%d-λ", i)
			file := "π.go"
			seed := math.MaxUint64 - uint64(i)
			r := startRun(t, RunConfig{TestID: name, Seed: seed, Profile: Profile{MaxRuns: 32}})
			nextAs[LoadFailures](t, r)
			check(t, r.ReportFailures(nil))
			for j := range 32 {
				c := nextAs[Explore](t, r)
				runtime.Gosched()
				words := []uint64{seed, 0, uint64(j)}
				token, err := EncodeToken(seed, name, &file, words, nil)
				check(t, err)
				got, err := DecodeToken(token)
				check(t, err)
				want, next := Fill(c.Seed, 8)
				if !slices.Equal(c.Words, want) || next != c.Next ||
					!slices.Equal(got.Words, words) || got.Identity == nil || got.Identity.Name != name ||
					got.Identity.File == nil || *got.Identity.File != file {
					t.Fatalf("mixed buffers: %+v %+v", c, got)
				}
				check(t, r.ReportTrial(TrialReport{Words: words}))
			}
			if res := nextAs[Result](t, r); res.Seed != seed || res.Runs != 32 || res.Failure != nil {
				t.Fatalf("wrong result: %+v", res)
			}
		})
	}
}

func TestMalformedMessages(t *testing.T) {
	for _, tc := range []struct {
		tag uint32
		msg []byte
	}{
		{7, nil}, {trialTag, []byte{3}}, {trialTag, []byte{2, 9, 0, 0, 0, 0, 0, 0, 0, 0}},
		{saveTag, []byte{255, 255, 255, 255}}, {loadTag, []byte{0}},
		{printTag, []byte{1, 0, 0, 0, 255}}, {doneTag, nil},
	} {
		if _, err := decodeNeed(tc.tag, output{msg: tc.msg}); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}
