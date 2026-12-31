// Package record writes Tear's frame-series recording format from a Go host.
//
// A Recorder writes its images to frames/NNNN.png, its index to frames.jsonl,
// and its declaration to artifacts.json. The filenames are fixed: the node and
// label are metadata only and never become paths.
package record

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const (
	framesDirName   = "frames"
	indexFileName   = "frames.jsonl"
	artifactsName   = "artifacts.json"
	frameSeries     = "frame-series"
	frameSeriesMIME = "application/vnd.tear.frame-series+jsonl"
)

// Recorder writes frames captured during a trial into one recording directory.
// A Recorder with an empty directory is disabled: Capture and Close do nothing.
// Methods are safe for concurrent use.
type Recorder struct {
	mu       sync.Mutex
	dir      string
	node     string
	enabled  bool
	closed   bool
	closeErr error
	loaded   bool
	nextSeq  int64
	width    int
	height   int
}

// New returns a recorder writing to dir for node. An empty dir disables recording.
func New(dir, node string) *Recorder {
	return &Recorder{dir: dir, node: node, enabled: dir != ""}
}

type frameRecord struct {
	Seq   int64  `json:"seq"`
	TNS   string `json:"tNs"`
	File  string `json:"file"`
	W     int    `json:"w"`
	H     int    `json:"h"`
	Label string `json:"label,omitempty"`
}

type frameRecordRead struct {
	Seq   *int64  `json:"seq"`
	TNS   *string `json:"tNs"`
	File  *string `json:"file"`
	W     *int    `json:"w"`
	H     *int    `json:"h"`
	Label *string `json:"label"`
}

type artifactEntry struct {
	Node string       `json:"node"`
	Kind string       `json:"kind"`
	Mime string       `json:"mime"`
	Path string       `json:"path"`
	Meta artifactMeta `json:"meta"`
}

type artifactMeta struct {
	Width  int   `json:"width"`
	Height int   `json:"height"`
	Frames int64 `json:"frames"`
}

// Capture encodes frame as a PNG and appends it to the frame-series at nowNS,
// in tear's virtual clock nanoseconds. It writes the frame, index line and
// artifact declaration immediately, so unclosed frames are not retained in
// memory.
func (r *Recorder) Capture(nowNS uint64, frame image.Image, label string) error {
	if !r.enabled {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errors.New("record: recorder is closed")
	}
	if frame == nil {
		return errors.New("record: frame is nil")
	}
	bounds := frame.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width < 1 || height < 1 {
		return fmt.Errorf("record: frame has empty bounds %v", bounds)
	}
	if err := r.loadLocked(); err != nil {
		return err
	}
	if err := r.ensureDirsLocked(); err != nil {
		return err
	}

	seq := r.nextSeq
	var name, framePath string
	for {
		name = fmt.Sprintf("%04d.png", seq)
		framePath = filepath.Join(r.dir, framesDirName, name)
		_, err := os.Lstat(framePath)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return fmt.Errorf("record: check frame %s: %w", framePath, err)
		}
		if seq == math.MaxInt64 {
			return errors.New("record: frame sequence exhausted")
		}
		seq++
	}
	if seq == math.MaxInt64 {
		return errors.New("record: frame sequence exhausted")
	}

	if err := writeFrame(framePath, frame); err != nil {
		return err
	}
	rec := frameRecord{
		Seq:   seq,
		TNS:   strconv.FormatUint(nowNS, 10),
		File:  framesDirName + "/" + name,
		W:     width,
		H:     height,
		Label: label,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		_ = os.Remove(framePath)
		return fmt.Errorf("record: encode frame metadata: %w", err)
	}
	line = append(line, '\n')

	oldExisted, oldSize, err := r.appendIndexLocked(line)
	if err != nil {
		_ = os.Remove(framePath)
		return err
	}

	newWidth, newHeight := r.width, r.height
	if width > newWidth {
		newWidth = width
	}
	if height > newHeight {
		newHeight = height
	}
	entry := artifactEntry{
		Node: r.node,
		Kind: frameSeries,
		Mime: frameSeriesMIME,
		Path: indexFileName,
		Meta: artifactMeta{
			Width:  newWidth,
			Height: newHeight,
			Frames: seq + 1,
		},
	}
	if err := r.declareLocked(entry); err != nil {
		return errors.Join(err, r.rollbackLocked(oldExisted, oldSize, framePath))
	}

	r.nextSeq = seq + 1
	r.width = newWidth
	r.height = newHeight
	return nil
}

// Close finishes the recorder. It reports an invalid or corrupt existing
// recording even when no frame was captured. Close is idempotent.
func (r *Recorder) Close() error {
	if !r.enabled {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return r.closeErr
	}
	r.closed = true
	if !r.loaded {
		if err := r.loadLocked(); err != nil {
			r.closeErr = err
			return err
		}
	}
	return nil
}

func writeFrame(path string, frame image.Image) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".frame-*.tmp")
	if err != nil {
		return fmt.Errorf("record: create temporary frame in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := png.Encode(tmp, frame); err != nil {
		return fmt.Errorf("record: encode frame: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		return fmt.Errorf("record: chmod frame %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("record: close frame %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("record: write frame %s: %w", path, err)
	}
	done = true
	return nil
}

func (r *Recorder) loadLocked() error {
	if r.loaded {
		return nil
	}
	rootExists := false
	info, err := os.Stat(r.dir)
	switch {
	case err == nil:
		if !info.IsDir() {
			return fmt.Errorf("record: record directory %s is not a directory", r.dir)
		}
		rootExists = true
	case errors.Is(err, fs.ErrNotExist):
	default:
		return fmt.Errorf("record: stat record directory %s: %w", r.dir, err)
	}

	var nextSeq int64
	var width, height int
	if rootExists {
		framesPath := filepath.Join(r.dir, framesDirName)
		if info, err := os.Lstat(framesPath); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return fmt.Errorf("record: %s is not a directory", framesPath)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("record: stat %s: %w", framesPath, err)
		}

		indexPath := filepath.Join(r.dir, indexFileName)
		if info, err := os.Lstat(indexPath); err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("record: %s is not a regular file", indexPath)
			}
			nextSeq, width, height, err = readIndex(indexPath)
			if err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("record: stat %s: %w", indexPath, err)
		}

		artifactsPath := filepath.Join(r.dir, artifactsName)
		if _, err := readOtherArtifacts(artifactsPath, indexFileName); err != nil {
			return err
		}
	}
	r.nextSeq = nextSeq
	r.width = width
	r.height = height
	r.loaded = true
	return nil
}

func (r *Recorder) ensureDirsLocked() error {
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return fmt.Errorf("record: create record directory %s: %w", r.dir, err)
	}
	framesPath := filepath.Join(r.dir, framesDirName)
	if info, err := os.Lstat(framesPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("record: %s is not a directory", framesPath)
		}
	} else if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(framesPath, 0o755); err != nil {
			return fmt.Errorf("record: create frames directory %s: %w", framesPath, err)
		}
	} else {
		return fmt.Errorf("record: stat %s: %w", framesPath, err)
	}
	return nil
}

func readIndex(path string) (nextSeq int64, width, height int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("record: open %s: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	lineNo := 0
	maxSeq := int64(-1)
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var raw frameRecordRead
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			return 0, 0, 0, fmt.Errorf("record: corrupt %s line %d: %w", path, lineNo, err)
		}
		if raw.Seq == nil || raw.TNS == nil || raw.File == nil || raw.W == nil || raw.H == nil {
			return 0, 0, 0, fmt.Errorf("record: corrupt %s line %d: missing frame field", path, lineNo)
		}
		if *raw.Seq < 0 || *raw.W < 1 || *raw.H < 1 || *raw.File == "" || !decimal(*raw.TNS) {
			return 0, 0, 0, fmt.Errorf("record: corrupt %s line %d: invalid frame fields", path, lineNo)
		}
		if *raw.Seq > maxSeq {
			maxSeq = *raw.Seq
		}
		if *raw.W > width {
			width = *raw.W
		}
		if *raw.H > height {
			height = *raw.H
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, 0, 0, fmt.Errorf("record: read %s: %w", path, err)
	}
	if maxSeq < 0 {
		return 0, width, height, nil
	}
	if maxSeq == math.MaxInt64 {
		return 0, 0, 0, fmt.Errorf("record: corrupt %s: frame sequence overflow", path)
	}
	return maxSeq + 1, width, height, nil
}

func decimal(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (r *Recorder) appendIndexLocked(line []byte) (existed bool, oldSize int64, err error) {
	indexPath := filepath.Join(r.dir, indexFileName)
	if info, statErr := os.Lstat(indexPath); statErr == nil {
		if !info.Mode().IsRegular() {
			return false, 0, fmt.Errorf("record: %s is not a regular file", indexPath)
		}
		existed = true
		oldSize = info.Size()
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return false, 0, fmt.Errorf("record: stat %s: %w", indexPath, statErr)
	}

	f, err := os.OpenFile(indexPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return existed, oldSize, fmt.Errorf("record: open %s: %w", indexPath, err)
	}
	n, writeErr := f.Write(line)
	if writeErr == nil && n != len(line) {
		writeErr = io.ErrShortWrite
	}
	if writeErr != nil {
		_ = f.Truncate(oldSize)
		_ = f.Close()
		r.rollbackIndexFile(existed, oldSize)
		return existed, oldSize, fmt.Errorf("record: append %s: %w", indexPath, writeErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		r.rollbackIndexFile(existed, oldSize)
		return existed, oldSize, fmt.Errorf("record: close %s: %w", indexPath, closeErr)
	}
	return existed, oldSize, nil
}

func (r *Recorder) rollbackLocked(existed bool, oldSize int64, framePath string) error {
	var errs []error
	if err := r.rollbackIndexFile(existed, oldSize); err != nil {
		errs = append(errs, err)
	}
	if err := os.Remove(framePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("record: remove frame %s: %w", framePath, err))
	}
	return errors.Join(errs...)
}

func (r *Recorder) rollbackIndexFile(existed bool, oldSize int64) error {
	indexPath := filepath.Join(r.dir, indexFileName)
	if existed {
		if err := os.Truncate(indexPath, oldSize); err != nil {
			return fmt.Errorf("record: roll back %s: %w", indexPath, err)
		}
		return nil
	}
	if err := os.Remove(indexPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("record: roll back %s: %w", indexPath, err)
	}
	return nil
}

func (r *Recorder) declareLocked(entry artifactEntry) error {
	artifactsPath := filepath.Join(r.dir, artifactsName)
	others, err := readOtherArtifacts(artifactsPath, indexFileName)
	if err != nil {
		return err
	}
	rawEntry, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("record: encode artifact entry: %w", err)
	}
	entries := append(others, rawEntry)
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fmt.Errorf("record: encode %s: %w", artifactsPath, err)
	}
	data = append(data, '\n')
	return writeAtomic(artifactsPath, data)
}

func readOtherArtifacts(path, ownPath string) ([]json.RawMessage, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("record: stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("record: %s is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("record: read %s: %w", path, err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, fmt.Errorf("record: corrupt %s: expected a JSON array", path)
	}
	var all []json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("record: corrupt %s: %w", path, err)
	}
	others := make([]json.RawMessage, 0, len(all))
	for i, raw := range all {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("record: corrupt %s entry %d: expected a JSON object", path, i)
		}
		if p, ok := obj["path"]; ok {
			var value string
			if err := json.Unmarshal(p, &value); err != nil {
				return nil, fmt.Errorf("record: corrupt %s entry %d: path is not a string", path, i)
			}
			if value == ownPath {
				continue
			}
		}
		others = append(others, raw)
	}
	return others, nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("record: create temporary file for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("record: write %s: %w", path, err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		return fmt.Errorf("record: chmod %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("record: close %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("record: replace %s: %w", path, err)
	}
	done = true
	return nil
}
