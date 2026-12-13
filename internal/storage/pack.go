package storage

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
)

// PackedSuffix marks an event log stored compressed.
//
// A conversation that is archived is never appended to, so its logs are the one
// place where compression costs nothing at read time: the reader decompresses
// the whole layer instead of seeking into it, and the writer expands it again
// the moment something is appended.
const PackedSuffix = ".gz"

// PackLayer compresses path into path.PackedSuffix and removes the original.
//
// The bytes are read back and compared before the original is deleted: a
// conversation is not something to lose to a compressor bug, and the cost of the
// check is one decompression of a file that was just written.
func PackLayer(store FileStore, path string) error {
	raw, err := store.Read(path)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if _, err := writer.Write(raw); err != nil {
		_ = writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	if err := store.Write(path+PackedSuffix, packed.Bytes()); err != nil {
		return err
	}
	back, err := Unpack(store, path+PackedSuffix)
	if err != nil {
		return err
	}
	if !bytes.Equal(back, raw) {
		// Keep the original: a mismatch means the packed copy cannot be trusted.
		_ = store.Delete(path + PackedSuffix)
		return errors.New("packed log does not round-trip; original kept")
	}
	return store.Delete(path)
}

// UnpackLayer restores path from path.PackedSuffix and removes the packed copy.
func UnpackLayer(store FileStore, path string) error {
	raw, err := Unpack(store, path+PackedSuffix)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if err := store.Write(path, raw); err != nil {
		return err
	}
	return store.Delete(path + PackedSuffix)
}

// Unpack reads a packed file and returns its contents.
func Unpack(store FileStore, packedPath string) ([]byte, error) {
	packed, err := store.Read(packedPath)
	if err != nil {
		return nil, err
	}
	reader, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	return io.ReadAll(reader)
}

// Packed reports whether a log is stored compressed.
func Packed(store FileStore, path string) bool {
	return !store.Exists(path) && store.Exists(path+PackedSuffix)
}
