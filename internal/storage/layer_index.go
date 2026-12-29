package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"path/filepath"
)

// LayerIndexSuffix marks the per-layer byte offset index file: flow.jsonl has
// flow.jsonl.idx. The three layer files keep their names and existence, so the
// half-dozen places that decide "is this a session" by looking for flow.jsonl
// keep working; the index only adds random access.
//
// One record is 24 bytes, fixed width, appended as events land:
//
//	seq int64 | offset int64 | length int64   (big endian)
//
// Records are in append order, which is seq order within one layer.
const LayerIndexSuffix = ".idx"

const layerIndexRecordBytes = 24

// ErrIndexOutOfRange reports that an index entry points past the layer file.
// A reader that sees it treats the index as unusable and reads the whole log.
var ErrIndexOutOfRange = errors.New("layer index entry is out of range")

// LayerIndex is one event's byte range inside its layer file.
type LayerIndex struct {
	Seq    int64
	Offset int64
	Length int64
}

// layerIndexPath returns the index path for one layer file.
func layerIndexPath(layerPath string) string {
	return layerPath + LayerIndexSuffix
}

// derivedLayerIndexPath is where the index of an old session is backfilled.
// The session directory of an old session is read-only — reading it must not
// add files there — so the derived copy lives in the shared cache tree beside
// the session index database:
//
//	.agents/data/sessions/<id>/flow.jsonl
//	.agents/data/session-index/layers/<id>/flow.jsonl.idx
func derivedLayerIndexPath(layerPath string) string {
	cleaned := filepath.Clean(layerPath)
	dir := filepath.Dir(cleaned)
	sessionsDir := filepath.Dir(dir)
	dataDir := filepath.Dir(sessionsDir)
	if filepath.Base(sessionsDir) != "sessions" || filepath.Base(dataDir) != "data" || filepath.Base(filepath.Dir(dataDir)) != ".agents" {
		return ""
	}
	return filepath.Join(dataDir, "session-index", "layers", filepath.Base(dir), filepath.Base(cleaned)+LayerIndexSuffix)
}

// encodeLayerIndexRecord packs one record.
func encodeLayerIndexRecord(entry LayerIndex) []byte {
	buf := make([]byte, layerIndexRecordBytes)
	binary.BigEndian.PutUint64(buf[0:8], uint64(entry.Seq))
	binary.BigEndian.PutUint64(buf[8:16], uint64(entry.Offset))
	binary.BigEndian.PutUint64(buf[16:24], uint64(entry.Length))
	return buf
}

// decodeLayerIndex parses an index file's bytes into records.
func decodeLayerIndex(data []byte) []LayerIndex {
	if len(data) < layerIndexRecordBytes {
		return nil
	}
	entries := make([]LayerIndex, 0, len(data)/layerIndexRecordBytes)
	for offset := 0; offset+layerIndexRecordBytes <= len(data); offset += layerIndexRecordBytes {
		entries = append(entries, LayerIndex{
			Seq:    int64(binary.BigEndian.Uint64(data[offset : offset+8])),
			Offset: int64(binary.BigEndian.Uint64(data[offset+8 : offset+16])),
			Length: int64(binary.BigEndian.Uint64(data[offset+16 : offset+24])),
		})
	}
	return entries
}

// appendLayerIndexRecord adds one record to the layer's index file.
func appendLayerIndexRecord(fs FileStore, layerPath string, entry LayerIndex) error {
	return appendLayerIndexRecordAt(fs, layerIndexPath(layerPath), entry)
}

// appendLayerIndexRecordAt adds one record to the index file at indexPath.
func appendLayerIndexRecordAt(fs FileStore, indexPath string, entry LayerIndex) error {
	if fs == nil {
		return nil
	}
	return fs.Append(indexPath, encodeLayerIndexRecord(entry))
}

// encodeLayerIndex packs every record into the bytes the index file holds.
func encodeLayerIndex(entries []LayerIndex) []byte {
	buf := make([]byte, 0, len(entries)*layerIndexRecordBytes)
	for _, entry := range entries {
		buf = append(buf, encodeLayerIndexRecord(entry)...)
	}
	return buf
}

// buildLayerIndex derives an index from one layer's complete log. It refuses
// anything the coverage check cannot accept — a partial last line, an empty
// line, an undecodable event, a seq that does not climb — so a caller can
// trust a true result without re-validating it.
func buildLayerIndex(data []byte) ([]LayerIndex, bool) {
	if len(data) == 0 {
		return nil, false
	}
	entries := make([]LayerIndex, 0, bytes.Count(data, []byte("\n")))
	offset := 0
	for offset < len(data) {
		end := bytes.IndexByte(data[offset:], '\n')
		if end < 0 {
			return nil, false
		}
		line := data[offset : offset+end+1]
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			return nil, false
		}
		var header struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(trimmed, &header); err != nil || header.Seq <= 0 {
			return nil, false
		}
		if n := len(entries); n > 0 && header.Seq <= entries[n-1].Seq {
			return nil, false
		}
		entries = append(entries, LayerIndex{Seq: header.Seq, Offset: int64(offset), Length: int64(len(line))})
		offset += len(line)
	}
	if len(entries) == 0 {
		return nil, false
	}
	return entries, true
}

// ReadLayerIndex reads one layer's index file. A missing index (an old
// session) returns nil, nil: the caller falls back to reading the whole log.
func ReadLayerIndex(fs FileStore, layerPath string) ([]LayerIndex, error) {
	data, err := fs.Read(layerIndexPath(layerPath))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return decodeLayerIndex(data), nil
}

// layerIndexUsable reports whether an index file describes its layer file
// completely and consistently.
//
// The index is appended best-effort after each event: a crash between the two
// writes, or a truncated file, leaves an index that covers only a prefix of the
// log. Reading through such an index would silently drop events, so the reader
// checks coverage before trusting it: whole 24-byte records, offsets starting
// at 0 and contiguous, seq strictly increasing, and the last record ending
// exactly at the layer file's size. Anything else means "read the whole file".
func layerIndexUsable(fs FileStore, layerPath string, entries []LayerIndex) ([]LayerIndex, bool) {
	if len(entries) == 0 {
		return nil, false
	}
	data, err := fs.Read(layerIndexPath(layerPath))
	if err != nil {
		return nil, false
	}
	return layerIndexUsableBytes(fs, layerPath, data, entries)
}

// layerIndexUsableBytes is layerIndexUsable over index bytes the caller has
// already read, for a caller that tried more than one index location.
func layerIndexUsableBytes(fs FileStore, layerPath string, data []byte, entries []LayerIndex) ([]LayerIndex, bool) {
	if len(entries) == 0 || len(data) == 0 || len(data)%layerIndexRecordBytes != 0 {
		return nil, false
	}
	size := int64(-1)
	if sizer, ok := fs.(FileReaderAt); ok {
		if got, err := sizer.Size(layerPath); err == nil {
			size = got
		} else if !errors.Is(err, ErrNotFound) {
			return nil, false
		}
	}
	if size < 0 {
		raw, err := fs.Read(layerPath)
		if err != nil {
			return nil, false
		}
		size = int64(len(raw))
	}
	var previousSeq, previousEnd int64
	for index, entry := range entries {
		if entry.Offset < 0 || entry.Length <= 0 {
			return nil, false
		}
		if index == 0 {
			if entry.Offset != 0 {
				return nil, false
			}
		} else if entry.Offset != previousEnd {
			return nil, false
		}
		if entry.Seq <= previousSeq && index > 0 {
			return nil, false
		}
		previousSeq = entry.Seq
		previousEnd = entry.Offset + entry.Length
		if previousEnd > size {
			return nil, false
		}
	}
	// The last record has to reach the end of the log: a short index means the
	// tail events are not covered and the index cannot be trusted.
	if previousEnd != size {
		return nil, false
	}
	return entries, true
}

// usableLayerIndexEntries returns a layer's index when it can be trusted. The
// index written alongside the log (a session that carries one) is tried
// first; an old session has none there, so the backfilled copy in the cache
// tree is tried next.
func usableLayerIndexEntries(fs FileStore, layerPath string) ([]LayerIndex, bool) {
	candidates := []string{layerIndexPath(layerPath)}
	if derived := derivedLayerIndexPath(layerPath); derived != "" {
		candidates = append(candidates, derived)
	}
	for _, indexPath := range candidates {
		data, err := fs.Read(indexPath)
		if err != nil {
			continue
		}
		entries := decodeLayerIndex(data)
		if len(entries) == 0 {
			continue
		}
		if _, ok := layerIndexUsableBytes(fs, layerPath, data, entries); ok {
			return entries, true
		}
	}
	return nil, false
}

// ReadLayerEvents reads the events whose seq falls in [fromSeq, toSeq] from one
// layer file, using the layer's offset index when it exists.
//
// Without an index (a session written before the index existed) the whole file
// is read, which is exactly what the old path did. With an index only the
// matching ranges are read through ReadRange: a reader of one turn never loads
// the rest of a multi-megabyte log.
func ReadLayerEvents(
	ctx context.Context,
	fs FileStore,
	layerPath string,
	fromSeq int64,
	toSeq int64,
) ([]SessionEvent, bool, error) {
	if err := contextErr(ctx); err != nil {
		return nil, false, err
	}
	entries, ok := usableLayerIndexEntries(fs, layerPath)
	if !ok {
		return nil, false, nil
	}
	selected := make([]LayerIndex, 0, len(entries))
	for _, entry := range entries {
		if entry.Seq < fromSeq || entry.Seq > toSeq || entry.Length <= 0 {
			continue
		}
		selected = append(selected, entry)
	}
	if len(selected) == 0 {
		return []SessionEvent{}, true, nil
	}
	chunks, err := readLayerSpans(fs, layerPath, layerSpans(selected))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, true, err
	}
	var out []SessionEvent
	for _, chunk := range chunks {
		for _, line := range splitEventLines(chunk) {
			replay := &SessionReplay{}
			if err := decodeEventLines(append(append([]byte{}, line...), '\n'), replay); err != nil {
				return nil, true, err
			}
			out = append(out, replay.Events...)
		}
	}
	return out, true, nil
}

// ReadLayerEventBytes reads the raw event lines of one layer whose seq lies in
// [fromSeq, toSeq] through the layer's byte offset index.
//
// indexed is false when the layer has no index file (an old session): the
// caller keeps its whole-file path. indexed is true with an empty slice when
// the index exists but holds no event in the range.
func ReadLayerEventBytes(
	ctx context.Context,
	fs FileStore,
	layerPath string,
	fromSeq int64,
	toSeq int64,
) (lines [][]byte, indexed bool, err error) {
	if err := contextErr(ctx); err != nil {
		return nil, false, err
	}
	entries, ok := usableLayerIndexEntries(fs, layerPath)
	if !ok {
		return nil, false, nil
	}
	selected := make([]LayerIndex, 0, len(entries))
	for _, entry := range entries {
		if entry.Seq < fromSeq || entry.Seq > toSeq || entry.Length <= 0 {
			continue
		}
		selected = append(selected, entry)
	}
	if len(selected) == 0 {
		return [][]byte{}, true, nil
	}
	chunks, err := readLayerSpans(fs, layerPath, layerSpans(selected))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, true, err
	}
	for _, chunk := range chunks {
		lines = append(lines, splitEventLines(chunk)...)
	}
	return lines, true, nil
}

// layerSpan is one contiguous byte run holding consecutive events. Entries in
// a valid index are offset-contiguous, so a turn's range is one span; reading
// a span in a single ReadRange keeps a request from opening the layer file once
// per event.
type layerSpan struct {
	offset int64
	length int64
}

// layerSpans merges consecutive entries whose byte ranges touch.
func layerSpans(entries []LayerIndex) []layerSpan {
	spans := make([]layerSpan, 0, 1)
	for _, entry := range entries {
		if entry.Length <= 0 {
			continue
		}
		if n := len(spans); n > 0 && spans[n-1].offset+spans[n-1].length == entry.Offset {
			spans[n-1].length += entry.Length
			continue
		}
		spans = append(spans, layerSpan{offset: entry.Offset, length: entry.Length})
	}
	return spans
}

// readLayerSpans reads each span's bytes once. A store without RangeReader
// reads the whole layer once and slices the spans out of it.
func readLayerSpans(fs FileStore, layerPath string, spans []layerSpan) ([][]byte, error) {
	if len(spans) == 0 {
		return nil, nil
	}
	reader, ok := fs.(RangeReader)
	if ok {
		chunks := make([][]byte, 0, len(spans))
		for _, span := range spans {
			data, err := reader.ReadRange(layerPath, span.offset, span.length)
			if err != nil {
				return nil, err
			}
			chunks = append(chunks, data)
		}
		return chunks, nil
	}
	data, err := fs.Read(layerPath)
	if err != nil {
		return nil, err
	}
	chunks := make([][]byte, 0, len(spans))
	for _, span := range spans {
		if span.offset < 0 || span.length <= 0 || span.offset+span.length > int64(len(data)) {
			return nil, ErrIndexOutOfRange
		}
		chunks = append(chunks, data[span.offset:span.offset+span.length])
	}
	return chunks, nil
}

// splitEventLines splits one span's bytes into trimmed, non-empty event lines.
func splitEventLines(data []byte) [][]byte {
	var lines [][]byte
	start := 0
	for index, char := range data {
		if char != '\n' {
			continue
		}
		if line := bytes.TrimSpace(data[start:index]); len(line) > 0 {
			lines = append(lines, line)
		}
		start = index + 1
	}
	if start < len(data) {
		if line := bytes.TrimSpace(data[start:]); len(line) > 0 {
			lines = append(lines, line)
		}
	}
	return lines
}

// readOneRangeFallback serves a store without ReadRange by reading the whole
// file and slicing. It keeps old stores working.
func readOneRangeFallback(fs FileStore, path string, entry LayerIndex) ([]byte, error) {
	data, err := fs.Read(path)
	if err != nil {
		return nil, err
	}
	if entry.Offset < 0 || entry.Length <= 0 || entry.Offset > int64(len(data)) {
		return nil, ErrIndexOutOfRange
	}
	end := entry.Offset + entry.Length
	if end > int64(len(data)) {
		end = int64(len(data))
	}
	return data[entry.Offset:end], nil
}

// SessionLayerPath returns the workspace-relative path of one layer file.
func SessionLayerPath(sessionID string, layer EventLayer) (string, error) {
	base, err := SessionDirectory(sessionID)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(base, layerFile(layer))), nil
}
