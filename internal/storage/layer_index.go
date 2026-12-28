package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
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
	if fs == nil {
		return nil
	}
	return fs.Append(layerIndexPath(layerPath), encodeLayerIndexRecord(entry))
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
	if err != nil || len(data) == 0 || len(data)%layerIndexRecordBytes != 0 {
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
	entries, err := ReadLayerIndex(fs, layerPath)
	if err != nil {
		return nil, false, err
	}
	if len(entries) == 0 {
		return nil, false, nil
	}
	entries, ok := layerIndexUsable(fs, layerPath, entries)
	if !ok {
		return nil, false, nil
	}
	ranges := make([]LayerIndex, 0, len(entries))
	for _, entry := range entries {
		if entry.Seq < fromSeq || entry.Seq > toSeq || entry.Length <= 0 {
			continue
		}
		ranges = append(ranges, entry)
	}
	if len(ranges) == 0 {
		return []SessionEvent{}, true, nil
	}
	reader, _ := fs.(RangeReader)
	var out []SessionEvent
	for _, entry := range ranges {
		var line []byte
		if reader != nil {
			line, err = reader.ReadRange(layerPath, entry.Offset, entry.Length)
		} else {
			line, err = readOneRangeFallback(fs, layerPath, entry)
		}
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, false, nil
			}
			return nil, true, err
		}
		// A range that ends mid-line still decodes when trimmed; a torn final
		// write is skipped by the caller's usual damaged-line tolerance.
		replay := &SessionReplay{}
		if err := decodeEventLines(append(bytes.TrimSpace(line), '\n'), replay); err != nil {
			return nil, true, err
		}
		out = append(out, replay.Events...)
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
	entries, err := ReadLayerIndex(fs, layerPath)
	if err != nil {
		return nil, false, err
	}
	if len(entries) == 0 {
		return nil, false, nil
	}
	if _, ok := layerIndexUsable(fs, layerPath, entries); !ok {
		return nil, false, nil
	}
	reader, _ := fs.(RangeReader)
	for _, entry := range entries {
		if entry.Seq < fromSeq || entry.Seq > toSeq || entry.Length <= 0 {
			continue
		}
		var line []byte
		if reader != nil {
			line, err = reader.ReadRange(layerPath, entry.Offset, entry.Length)
		} else {
			line, err = readOneRangeFallback(fs, layerPath, entry)
		}
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, false, nil
			}
			return nil, true, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		lines = append(lines, trimmed)
	}
	return lines, true, nil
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

func layerIndexLogPath(layer EventLayer) string {
	return fmt.Sprintf("layer index %s", layerFile(layer))
}
