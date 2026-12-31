package channel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"unicode/utf8"
)

const (
	maxLineBytes  = 1 << 20
	maxFrameBytes = 64 << 20
	maxDepth      = 64
	// Match tear_protocol::encode_chunked_frame's conservative envelope allowance.
	rawPerChunk = (maxLineBytes - 128) / 4 * 3
)

// ReadFrame returns one complete JSON object without the line ending. Only
// clean EOF between frames returns io.EOF. Framing errors stop the reader.
func (c *Conn) ReadFrame() ([]byte, error) {
	if c.closed.Load() {
		return nil, net.ErrClosed
	}
	if c.readErr != nil {
		return nil, c.readErr
	}
	frame, err := c.readFrame()
	if err != nil {
		c.chunks = reassembler{}
		c.readErr = err
	}
	return frame, err
}

func (c *Conn) readFrame() ([]byte, error) {
	for c.lines.Scan() {
		line := c.lines.Bytes()
		if len(line) > maxLineBytes {
			return nil, errors.New("host protocol line exceeds 1 MiB")
		}
		line = bytes.Trim(line, " \t\r")
		isChunk, err := inspectFrame(line)
		if err != nil {
			return nil, err
		}
		if !isChunk {
			// The next scan reuses the input buffer.
			return bytes.Clone(line), nil
		}
		part, err := decodeChunk(line)
		if err != nil {
			return nil, err
		}
		frame, err := c.chunks.push(part)
		if err != nil {
			return nil, err
		}
		if frame == nil {
			continue
		}
		// Rust and Swift encode the original line ending inside the last chunk.
		frame = bytes.Trim(bytes.TrimSuffix(frame, []byte("\n")), " \t\r")
		if err := checkUnchunked(frame); err != nil {
			return nil, err
		}
		return frame, nil
	}
	if err := c.lines.Err(); err != nil {
		return nil, fmt.Errorf("read host protocol line: %w", err)
	}
	if len(c.chunks.streams) != 0 {
		return nil, fmt.Errorf("truncated chunked frame: %w", io.ErrUnexpectedEOF)
	}
	return nil, io.EOF
}

// WriteFrame sends a single JSON object supplied without its trailing newline.
// All chunks of a frame are written before another writer can use the channel.
func (c *Conn) WriteFrame(frame []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return net.ErrClosed
	}
	if c.writeErr != nil {
		return c.writeErr
	}
	if len(frame) >= maxFrameBytes {
		return errors.New("host frame including newline exceeds 64 MiB")
	}
	if err := checkUnchunked(frame); err != nil {
		return err
	}
	if len(frame) < maxLineBytes {
		c.writeErr = writeLine(c.out, withNewline(frame))
	} else {
		c.writeErr = c.writeChunks(frame)
	}
	// The peer may not send another request until it sees this reply.
	if out, ok := c.out.(interface{ Flush() error }); ok && c.writeErr == nil {
		c.writeErr = out.Flush()
	}
	return c.writeErr
}

func withNewline(frame []byte) []byte {
	line := make([]byte, len(frame)+1)
	copy(line, frame)
	line[len(frame)] = '\n'
	return line
}

func writeLine(out io.Writer, line []byte) error {
	n, err := out.Write(line)
	if err == nil && n != len(line) {
		return io.ErrShortWrite
	}
	return err
}

func (c *Conn) writeChunks(frame []byte) error {
	// A stream id is independent of the request id (Swift's LockedWriter).
	c.streamID++
	part := chunk{ID: strconv.FormatUint(c.streamID, 10), Total: len(frame)/rawPerChunk + 1}
	for part.Seq = 0; part.Seq < part.Total; part.Seq++ {
		if len(frame) >= rawPerChunk {
			part.Data, frame = frame[:rawPerChunk], frame[rawPerChunk:]
		} else {
			part.Data = withNewline(frame)
		}
		line, err := json.Marshal(struct {
			Version int   `json:"v"`
			Chunk   chunk `json:"chunk"`
		}{4, part})
		if err != nil {
			return err
		}
		if err := writeLine(c.out, append(line, '\n')); err != nil {
			return err
		}
	}
	return nil
}

func checkUnchunked(frame []byte) error {
	isChunk, err := inspectFrame(frame)
	if isChunk {
		return errors.New("expected an unchunked host frame")
	}
	return err
}

// inspectFrame checks the JSON-lines boundary, not the request/reply schema.
// Scan validated bytes rather than materializing or re-encoding app values.
func inspectFrame(frame []byte) (bool, error) {
	if !utf8.Valid(frame) || bytes.ContainsAny(frame, "\r\n") || !json.Valid(frame) {
		return false, errors.New("host frame must be one line of valid UTF-8 JSON")
	}
	if bytes.TrimLeft(frame, " \t")[0] != '{' {
		return false, errors.New("stray output: expected a host JSON object")
	}
	depth := 0
	isChunk := false
	for i := 0; i < len(frame); i++ {
		switch frame[i] {
		case '{', '[':
			depth++
			if depth > maxDepth {
				return false, errors.New("host frame nesting exceeds 64 levels")
			}
		case '}', ']':
			depth--
		case '"':
			start := i
			for i++; frame[i] != '"'; i++ {
				if frame[i] == '\\' {
					i++
				}
			}
			// Only a top-level key denotes a chunk, never an app's data.
			if depth == 1 && isChunkKey(frame[start:i+1]) && bytes.HasPrefix(bytes.TrimLeft(frame[i+1:], " \t"), []byte(":")) {
				isChunk = true
			}
		}
	}
	return isChunk, nil
}

func isChunkKey(raw []byte) bool {
	if len(raw) == len(`"chunk"`) {
		return string(raw) == `"chunk"`
	}
	// An escaped key (e.g. "ch\u0075nk") denotes the same field.
	var key string
	return len(raw) <= 2+6*len("chunk") && bytes.IndexByte(raw, '\\') >= 0 &&
		json.Unmarshal(raw, &key) == nil && key == "chunk"
}
