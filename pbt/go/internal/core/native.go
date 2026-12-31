package core

/*
#cgo CFLAGS: -I${SRCDIR}/../../../../crates/tear-pbt-ffi/include
#cgo linux,amd64,!tear_source LDFLAGS: ${SRCDIR}/../../../swift/Artifacts/TearPBTCore.artifactbundle/x86_64-unknown-linux-gnu/libtear_pbt_ffi.a
#cgo linux,arm64,!tear_source LDFLAGS: ${SRCDIR}/../../../swift/Artifacts/TearPBTCore.artifactbundle/aarch64-unknown-linux-gnu/libtear_pbt_ffi.a
#cgo darwin,arm64,!tear_source LDFLAGS: ${SRCDIR}/../../../swift/Artifacts/TearPBTCore.xcframework/macos-arm64/libtear_pbt_ffi.a
#cgo tear_source LDFLAGS: ${SRCDIR}/../../../../target/release/libtear_pbt_ffi.a
#cgo linux LDFLAGS: -ldl -lpthread -lm
#include "tear_pbt.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"
)

const (
	abiVersion = 2
	maxBytes   = 1 << 30 // MAX_BYTES in tear-pbt-ffi/src/lib.rs
)

func init() {
	if header, lib := C.TEAR_PBT_ABI_VERSION, C.tear_pbt_abi_version(); header != abiVersion || lib != abiVersion {
		panic(fmt.Sprintf("tear-pbt: Go requires ABI %d, header is %d, linked library is %d; rebuild matching tear-pbt-ffi artifacts", abiVersion, header, lib))
	}
}

// The only unsafe views into Rust memory live inside these two functions.
// The ABI guarantees aligned, little-endian words on all supported platforms.
func sendInput(words []uint64, msg []byte) error {
	n := 8*len(words) + len(msg)
	if n == 0 {
		return nil
	}
	ptr := unsafe.Pointer(C.tear_pbt_scratch(C.uint32_t(n)))
	if ptr == nil {
		return errors.New("tear-pbt: scratch allocation failed")
	}
	copy(unsafe.Slice((*uint64)(ptr), len(words)), words)
	copy(unsafe.Slice((*byte)(ptr), n)[8*len(words):], msg)
	return nil
}

func copyOutput() (output, error) {
	ptr := unsafe.Pointer(C.tear_pbt_out_ptr())
	if ptr == nil {
		return output{}, errors.New("tear-pbt: null output")
	}
	header := *(*uint64)(ptr)
	count, size := int(uint32(header)), int(header>>32)
	if count > maxBytes/8 || size > maxBytes-8*count {
		return output{}, errors.New("tear-pbt: oversized output")
	}
	words := unsafe.Slice((*uint64)(ptr), 1+count)[1:]
	msg := unsafe.Slice((*byte)(ptr), 8+8*count+size)[8+8*count:]
	// Even an empty slice must not retain a pointer into thread-local storage.
	return output{words: append([]uint64(nil), words...), msg: append([]byte(nil), msg...)}, nil
}

// The Rust scratch and output buffers belong to the calling OS thread, not
// the handle. Never run user code or decode messages inside this section.
func exchange(words []uint64, w encoder, call func(C.uint32_t, C.uint32_t) (uint32, bool)) (uint32, output, error) {
	if w.err != nil {
		return 0, output{}, w.err
	}
	if len(words) > maxBytes/8 || len(w.buf) > maxBytes-8*len(words) {
		return 0, output{}, errors.New("tear-pbt: input exceeds ABI limit")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := sendInput(words, w.buf); err != nil {
		return 0, output{}, err
	}
	status, hasOutput := call(C.uint32_t(len(words)), C.uint32_t(len(w.buf)))
	// Successful run_new and run_report leave stale output in place.
	if !hasOutput {
		return status, output{}, nil
	}
	out, err := copyOutput()
	return status, out, err
}

func newHandle(w encoder) (uint32, error) {
	h, out, err := exchange(nil, w, func(_, n C.uint32_t) (uint32, bool) {
		h := uint32(C.tear_pbt_run_new(n))
		return h, h == 0
	})
	// Only zero signals failure here; even UINT32_MAX is a possible handle.
	if err == nil && h == 0 {
		err = out.failure("run_new")
	}
	return h, err
}

func freeHandle(handle uint32) { C.tear_pbt_run_free(C.uint32_t(handle)) }

func nextNeed(handle uint32) (uint32, output, error) {
	tag, out, err := exchange(nil, encoder{}, func(_, _ C.uint32_t) (uint32, bool) {
		return uint32(C.tear_pbt_run_next(C.uint32_t(handle))), true
	})
	if err == nil && tag == C.TEAR_PBT_ERROR {
		err = out.failure("run_next")
	}
	return tag, out, err
}

func reportNeed(handle uint32, words []uint64, w encoder) error {
	status, out, err := exchange(words, w, func(count, n C.uint32_t) (uint32, bool) {
		s := uint32(C.tear_pbt_run_report(C.uint32_t(handle), count, n))
		return s, s != 0
	})
	if err == nil && status != 0 {
		err = out.failure("run_report")
	}
	return err
}

// Fill returns n SplitMix64 words and the state immediately after them.
// A negative count or a request larger than the ABI buffer is a programming error.
func Fill(state uint64, n int) (words []uint64, next uint64) {
	if n < 0 || n > maxBytes/8 {
		panic("tear-pbt: invalid PRNG word count")
	}
	_, out, err := exchange(nil, encoder{}, func(_, _ C.uint32_t) (uint32, bool) {
		next = uint64(C.tear_pbt_prng_fill(C.uint64_t(state), C.uint32_t(n)))
		return 0, true
	})
	if err != nil {
		panic(err)
	}
	if len(out.words) != n || len(out.msg) != 0 {
		panic(out.failure("prng_fill"))
	}
	return out.words, next
}

// DeriveSubseed selects the same independent stream as the Rust runner.
func DeriveSubseed(seed, index, tag uint64) uint64 {
	return uint64(C.tear_pbt_derive_subseed(C.uint64_t(seed), C.uint64_t(index), C.uint64_t(tag)))
}

// Rank returns the simplicity rank of a valid atom.
func Rank(value, width, toward uint64) uint64 {
	return uint64(C.tear_pbt_rank_of(C.uint64_t(value), C.uint64_t(width), C.uint64_t(toward)))
}

// Clamp preserves a replayed atom's rank within new bounds. Width zero means 2^64.
func Clamp(value, width, toward, newWidth, newToward uint64) uint64 {
	return uint64(C.tear_pbt_replay_clamp(C.uint64_t(value), C.uint64_t(width), C.uint64_t(toward), C.uint64_t(newWidth), C.uint64_t(newToward)))
}

// SanitizeTestID returns the core's filename stem for a UTF-8 test id.
func SanitizeTestID(id string) string {
	var w encoder
	w.str(id)
	status, out, err := exchange(nil, w, func(_, n C.uint32_t) (uint32, bool) {
		return uint32(C.tear_pbt_sanitize_test_id(n)), true
	})
	if err != nil {
		panic(err)
	}
	if status != 0 {
		panic(out.failure("sanitize_test_id"))
	}
	stem, err := out.text()
	if err != nil {
		panic(err)
	}
	return stem
}

// EncodeToken encodes a plain tape. An empty name omits the property identity.
func EncodeToken(seed uint64, name string, file *string, words []uint64, spans []Span) (string, error) {
	var w encoder
	w.u64(seed)
	w.str(name)
	w.optStr(file)
	w.spans(spans)
	status, out, err := exchange(words, w, func(count, n C.uint32_t) (uint32, bool) {
		return uint32(C.tear_pbt_token_encode(count, n)), true
	})
	if err != nil {
		return "", err
	}
	if status != 0 {
		return "", out.failure("token_encode")
	}
	return out.text()
}

// DecodeToken accepts legacy and current tokens, including ones without identity.
func DecodeToken(token string) (DecodedToken, error) {
	var w encoder
	w.str(token)
	status, out, err := exchange(nil, w, func(_, n C.uint32_t) (uint32, bool) {
		return uint32(C.tear_pbt_token_decode(n)), true
	})
	if err != nil {
		return DecodedToken{}, err
	}
	if status != 0 {
		return DecodedToken{}, out.failure("token_decode")
	}
	return decodeTokenOutput(out)
}
