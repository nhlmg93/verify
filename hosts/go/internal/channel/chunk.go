package channel

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const (
	maxChunks  = 4096
	maxStreams = 16
)

type chunk struct {
	ID    string `json:"id"`
	Seq   int    `json:"seq"`
	Total int    `json:"total"`
	Data  []byte `json:"data"`
}

// Neither decoding into a struct (case folding) nor a map (last key wins)
// enforces the wire's exact, unique field names. Keep raw types until checked.
func chunkFields(raw []byte, count int) (map[string]json.RawMessage, error) {
	invalid := errors.New("chunk: expected an object with exactly the required fields")
	dec := json.NewDecoder(bytes.NewReader(raw))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return nil, invalid
	}
	fields := make(map[string]json.RawMessage, count)
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || len(fields) == count || fields[name] != nil {
			return nil, invalid
		}
		var field json.RawMessage
		if err := dec.Decode(&field); err != nil {
			return nil, invalid
		}
		fields[name] = field
	}
	if len(fields) != count {
		return nil, invalid
	}
	return fields, nil
}

func decodeChunk(line []byte) (chunk, error) {
	env, err := chunkFields(line, 2)
	if err != nil {
		return chunk{}, err
	}
	if string(env["v"]) != "4" {
		return chunk{}, errors.New("chunk: expected protocol version 4")
	}
	body, err := chunkFields(env["chunk"], 4)
	if err != nil {
		return chunk{}, err
	}
	var id string
	if json.Unmarshal(body["id"], &id) != nil || id == "" || len(id) > 1 && id[0] == '0' {
		return chunk{}, errors.New("chunk: expected a canonical decimal id string")
	}
	if _, err := strconv.ParseUint(id, 10, 53); err != nil {
		return chunk{}, errors.New("chunk: id must be a decimal integer below 2^53")
	}
	total, err := strconv.ParseUint(string(body["total"]), 10, 32)
	if err != nil || total < 1 || total > maxChunks {
		return chunk{}, errors.New("chunk: total must be in 1-4096")
	}
	seq, err := strconv.ParseUint(string(body["seq"]), 10, 32)
	if err != nil || seq >= total {
		return chunk{}, errors.New("chunk: seq out of range for total")
	}
	// Even Strict ignores CR and LF, which are not base64 on this wire.
	var encoded string
	if json.Unmarshal(body["data"], &encoded) != nil || encoded == "" || strings.ContainsAny(encoded, "\r\n") {
		return chunk{}, errors.New("chunk: expected a non-empty base64 payload")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return chunk{}, errors.New("chunk: invalid base64 payload")
	}
	return chunk{ID: id, Seq: int(seq), Total: int(total), Data: data}, nil
}

type partialFrame struct {
	parts    [][]byte
	received int
}

type reassembler struct {
	streams       map[string]*partialFrame
	inFlightBytes int
}

// push accepts out-of-order pieces and interleaved streams. The memory budget
// is shared across the connection, not multiplied by the number of streams.
func (r *reassembler) push(part chunk) ([]byte, error) {
	if r.inFlightBytes+len(part.Data) > maxFrameBytes {
		return nil, errors.New("chunk: in-flight frames exceed 64 MiB")
	}
	if r.streams == nil {
		r.streams = make(map[string]*partialFrame)
	}
	stream := r.streams[part.ID]
	if stream == nil {
		if len(r.streams) >= maxStreams {
			return nil, errors.New("chunk: more than 16 in-flight streams")
		}
		stream = &partialFrame{parts: make([][]byte, part.Total)}
		r.streams[part.ID] = stream
	} else if len(stream.parts) != part.Total {
		return nil, errors.New("chunk: changed total for in-flight stream")
	}
	if stream.parts[part.Seq] != nil {
		return nil, errors.New("chunk: duplicate seq for in-flight stream")
	}
	stream.parts[part.Seq] = part.Data
	r.inFlightBytes += len(part.Data)
	stream.received++
	if stream.received != part.Total {
		return nil, nil
	}
	delete(r.streams, part.ID)
	frame := bytes.Join(stream.parts, nil)
	r.inFlightBytes -= len(frame)
	return frame, nil
}
