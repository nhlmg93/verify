package channel

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
)

const (
	describe     = `{"v":4,"id":7,"op":"describe"}`
	closeRequest = `{"v":4,"id":1,"op":"close"}`
)

func TestReadFrameInterleavedStreams(t *testing.T) {
	// tear_protocol::encode_chunked_frame: zero-based seq, decimal-string
	// stream id, standard base64, and the original LF inside the payload.
	wire := strings.Join([]string{
		`{"v":4,"chunk":{"id":"7","seq":1,"total":2,"data":"Im9wIjoiZGVzY3JpYmUifQo="}}`,
		`{"v":4,"chunk":{"id":"0","seq":0,"total":2,"data":"eyJ2Ijo0LCJpZCI6MSw="}}`,
		" \t" + describe + " \r",
		`{"v":4,"chunk":{"id":"0","seq":1,"total":2,"data":"Im9wIjoiY2xvc2UifQ=="}}`,
		`{"ch\u0075nk":{"total":2,"seq":0,"id":"7","data":"eyJ2Ijo0LCJpZCI6Nyw="},"v":4}`,
		`{"v":4,"chunk":{"id":"9007199254740991","seq":0,"total":1,"data":"eyJ2Ijo0LCJpZCI6MSwib3AiOiJjbG9zZSJ9DQo="}}`,
		closeRequest, // a final frame at EOF without LF
	}, "\n")
	c := New(iotest.OneByteReader(strings.NewReader(wire)), io.Discard)
	var frames [][]byte
	for _, want := range []string{describe, closeRequest, describe, closeRequest, closeRequest} {
		frame, err := c.ReadFrame()
		if err != nil || string(frame) != want {
			t.Fatalf("ReadFrame = %q, %v, want %s", frame, err, want)
		}
		frames = append(frames, frame)
	}
	if string(frames[0]) != describe || c.chunks.inFlightBytes != 0 || len(c.chunks.streams) != 0 {
		t.Fatal("read reused a returned buffer or retained completed streams")
	}
	if _, err := c.ReadFrame(); err != io.EOF {
		t.Fatalf("expected clean EOF, got %v", err)
	}
}

func TestWriteFrameMatchesV4ChunkBytes(t *testing.T) {
	const limit = 1 << 20
	const stride = (limit - 128) / 4 * 3
	// Cut a UTF-8 code point in half and exercise an exact chunk boundary.
	const prefix = `{"v":4,"id":7,"result":{"chunk":"`
	for _, size := range []int{limit - 1, limit, 2*stride - 1, 2 * stride, 3 << 20} {
		frame := prefix + strings.Repeat("x", stride-1-len(prefix)) + "☀"
		frame += strings.Repeat("y", size-len(frame)-3) + `"}}`
		var wire bytes.Buffer
		if err := New(nil, &wire).WriteFrame([]byte(frame)); err != nil {
			t.Fatal(err)
		}
		raw := frame + "\n"
		if len(raw) <= limit {
			if wire.String() != raw {
				t.Fatal("changed an unchunked line")
			}
		} else {
			pieces := bytes.SplitAfter(wire.Bytes(), []byte("\n"))
			total := (len(raw) + stride - 1) / stride
			if len(pieces) != total+1 || len(pieces[total]) != 0 {
				t.Fatalf("expected %d newline-terminated chunks", total)
			}
			for seq, line := range pieces[:total] {
				data := raw[seq*stride : min((seq+1)*stride, len(raw))]
				want := fmt.Sprintf(`{"v":4,"chunk":{"id":"1","seq":%d,"total":%d,"data":"%s"}}`+"\n", seq, total, base64.StdEncoding.EncodeToString([]byte(data)))
				if len(line) > limit || string(line) != want {
					t.Fatalf("size %d chunk %d: wrong v4 bytes (%d bytes)", size, seq, len(line))
				}
			}
		}
		got, err := New(&wire, io.Discard).ReadFrame()
		if err != nil || string(got) != frame {
			t.Fatalf("size %d: reassembled %d bytes, err %v", size, len(got), err)
		}
	}
}

func TestReadFrameRejectsCorruptChunks(t *testing.T) {
	const good = `{"v":4,"chunk":{"id":"1","seq":0,"total":2,"data":"YWJj"}}`
	bad := []string{
		`{"v":4,"chunk":null}`, `{"v":4,"chunk":{}}`,
		`{"v":2,"chunk":{"id":"1","seq":0,"total":1,"data":"YQ=="}}`,
		good + "\n" + good,
		good + "\n" + strings.Replace(good, `"total":2`, `"total":3`, 1),
	}
	for _, change := range [][2]string{
		{`"v":4`, `"v":3`}, {`"v":4`, `"V":4`}, {`"v":4`, `"v":4,"v":4`},
		{`"v":4`, `"v":4,"x":1`}, {`"id":"1"`, `"id":"1","x":1`},
		{`"id":"1"`, `"id":"1","i\u0064":"2"`}, {`"id":"1"`, `"id":1`},
		{`"1"`, `"01"`}, {`"1"`, `"9007199254740992"`}, {`"1"`, `"-1"`},
		{`"seq":0,`, ``}, {`"seq":0`, `"Seq":0`}, {`"seq":0`, `"seq":null`},
		{`"seq":0`, `"seq":-0`}, {`"seq":0`, `"seq":2`}, {`"seq":0`, `"seq":"0"`},
		{`"total":2`, `"total":0`}, {`"total":2`, `"total":4097`},
		{`"total":2`, `"total":4294967295`}, {`"total":2`, `"total":2.0`},
		{`"YWJj"`, `null`}, {`YWJj`, ``}, {`YWJj`, `YQ`}, {`YWJj`, `YQ==\n`},
		{`YWJj`, `Y=Q=`}, {`YWJj`, `!@#$`}, {`YWJj`, `YR==`},
	} {
		bad = append(bad, strings.Replace(good, change[0], change[1], 1))
	}
	for _, line := range bad {
		c := New(strings.NewReader(line+"\n"+describe+"\n"), io.Discard)
		if _, err := c.ReadFrame(); err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("did not reject %s immediately: %v", line, err)
		}
	}
	c := New(strings.NewReader(good+"\n"), io.Discard)
	if _, err := c.ReadFrame(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected truncated chunked frame, got %v", err)
	}
}

func TestChunkResourceLimits(t *testing.T) {
	var input strings.Builder
	for id := 0; id <= 16; id++ {
		fmt.Fprintf(&input, `{"v":4,"chunk":{"id":"%d","seq":0,"total":4096,"data":"YQ=="}}`+"\n", id)
	}
	if _, err := New(strings.NewReader(input.String()), io.Discard).ReadFrame(); err == nil || !strings.Contains(err.Error(), "in-flight streams") {
		t.Fatalf("expected stream limit, got %v", err)
	}
	// Share one backing array to exercise the full aggregate limit cheaply.
	var r reassembler
	data := make([]byte, 512<<10)
	for seq := 0; seq < 128; seq++ {
		if _, err := r.push(chunk{ID: "1", Seq: seq, Total: 129, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.push(chunk{ID: "2", Total: 2, Data: []byte("x")}); err == nil {
		t.Fatal("allowed a second stream past the 64 MiB aggregate limit")
	}
}

func TestHostFrameValidation(t *testing.T) {
	deep := func(n int) string {
		return `{"v":4,"id":1,"result":` + strings.Repeat("[", n) + `"\"[[["` + strings.Repeat("]", n) + `}`
	}
	var out bytes.Buffer
	c := New(nil, &out)
	for _, frame := range []string{"", "log", "null", "[]", "{", "{}{}", "{\"x\":\"\xff\"}", deep(64), `{"v":4,"chunk":{}}`} {
		if err := c.WriteFrame([]byte(frame)); err == nil || out.Len() != 0 {
			t.Errorf("wrote invalid frame %q", frame)
		}
		chunked := fmt.Sprintf(`{"v":4,"chunk":{"id":"1","seq":0,"total":1,"data":"%s"}}`, base64.StdEncoding.EncodeToString([]byte(frame)))
		for _, line := range []string{frame, chunked} {
			if _, err := New(strings.NewReader(line+"\n"), io.Discard).ReadFrame(); err == nil || err == io.EOF {
				t.Errorf("read invalid frame %q", line)
			}
		}
	}
	if err := c.WriteFrame([]byte(describe + "\n")); err == nil || out.Len() != 0 {
		t.Fatal("accepted a newline from the caller")
	}
	if err := c.WriteFrame([]byte(deep(63))); err != nil {
		t.Fatal(err)
	}
	for _, tail := range []string{"\n", ""} {
		input := strings.NewReader(strings.Repeat(" ", 2<<20) + describe + tail)
		if _, err := New(input, io.Discard).ReadFrame(); err == nil || input.Len() < 1<<19 {
			t.Fatal("did not fail before consuming an unbounded line")
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestChannelIOErrors(t *testing.T) {
	failure := errors.New("pipe failed")
	c := New(iotest.ErrReader(failure), shortWriter{})
	if _, err := c.ReadFrame(); !errors.Is(err, failure) {
		t.Fatalf("read error: %v", err)
	}
	if err := c.WriteFrame([]byte(describe)); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("write error: %v", err)
	}
}

func TestWriteFrameFlushesReply(t *testing.T) {
	var out bytes.Buffer
	c := New(nil, bufio.NewWriter(&out))
	if err := c.WriteFrame([]byte(describe)); err != nil {
		t.Fatal(err)
	}
	if out.String() != describe+"\n" {
		t.Fatal("reply not available before the next request")
	}
}

func TestConcurrentWriteFrame(t *testing.T) {
	var wire bytes.Buffer
	c := New(&wire, &wire)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.WriteFrame([]byte(describe)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if wire.String() != strings.Repeat(describe+"\n", 8) {
		t.Fatal("replies interleaved")
	}
}
