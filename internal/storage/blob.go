package storage

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// Blob directory layout, inside the session directory:
//
//	blobs/<sha256[:2]>/<sha256>.gz
//
// A blob is content addressed: the same checkpoint written by 56 turns is one
// file, not 56 copies of a multi-megabyte transcript. Blobs live under the
// session directory because a session is the unit that is listed, archived,
// deleted and garbage collected.
const (
	BlobDirName = "blobs"
	BlobSuffix  = ".gz"
	// MaxBlobBytes bounds one decompressed blob. A larger payload keeps its
	// metadata only: decoding it in one request would cost more memory than a
	// page is allowed to hold.
	MaxBlobBytes = 64 << 20
	// MaxBlobReadBytes bounds one request's decoded bytes: reading a blob stops
	// at this much, even when the blob itself is smaller than MaxBlobBytes.
	MaxBlobReadBytes = 32 << 20
	// BlobThreshold is the smallest messages list worth externalising. Below it
	// the inline form stays: it is cheaper than an extra file and its read.
	BlobThreshold = 4 << 10
)

// Errors a blob read can report.
var (
	ErrBlobNotFound = errors.New("blob not found")
	// ErrBlobTooLarge reports that a blob's decompressed size exceeded the
	// read limit. The caller keeps the metadata and skips the body.
	ErrBlobTooLarge = errors.New("blob exceeds the size cap")
)

// BlobRef is the reference stored inside an event payload where the body used
// to be: {"messages_blob":"sha256:<hex>","count":N,"bytes":N}.
type BlobRef struct {
	SHA   string `json:"sha256"`
	Count int    `json:"count"`
	Bytes int    `json:"bytes"`
}

// PayloadMarker is the payload key carrying a BlobRef.
const PayloadMarker = "messages_blob"

// BlobStore reads and writes the per-session content-addressed blobs.
type BlobStore struct {
	files FileStore
}

func NewBlobStore(files FileStore) *BlobStore {
	return &BlobStore{files: files}
}

// blobPath returns the workspace-relative path of one blob.
func blobPath(sessionID, sha string) (string, error) {
	base, err := SessionDirectory(sessionID)
	if err != nil {
		return "", err
	}
	if len(sha) < 2 {
		return "", fmt.Errorf("blob hash %q is too short", sha)
	}
	if err := ValidateArtifactName("blob hash", sha); err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(base, BlobDirName, sha[:2], sha+BlobSuffix)), nil
}

// Put stores data and returns its reference. The same content is written once:
// an existing blob is left untouched.
func (s *BlobStore) Put(ctx context.Context, sessionID string, data []byte) (BlobRef, error) {
	if err := contextErr(ctx); err != nil {
		return BlobRef{}, err
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	path, err := blobPath(sessionID, sha)
	if err != nil {
		return BlobRef{}, err
	}
	if !s.files.Exists(path) {
		var packed bytes.Buffer
		writer := gzip.NewWriter(&packed)
		if _, err := writer.Write(data); err != nil {
			_ = writer.Close()
			return BlobRef{}, err
		}
		if err := writer.Close(); err != nil {
			return BlobRef{}, err
		}
		if err := s.files.Write(path, packed.Bytes()); err != nil {
			return BlobRef{}, err
		}
	}
	return BlobRef{SHA: "sha256:" + sha, Count: 0, Bytes: len(data)}, nil
}

// blobHash strips the "sha256:" prefix and validates the hex.
func blobHash(ref string) (string, error) {
	sha := strings.TrimPrefix(strings.TrimSpace(ref), "sha256:")
	if len(sha) != 64 {
		return "", fmt.Errorf("blob reference %q is not a sha256 hash", ref)
	}
	for _, r := range sha {
		switch {
		case r >= 'a' && r <= 'f', r >= '0' && r <= '9':
		default:
			return "", fmt.Errorf("blob reference %q is not a sha256 hash", ref)
		}
	}
	return sha, nil
}

// Open streams one blob's decompressed bytes. The compressed file is opened as
// a stream (never read whole into memory) and gzip reads it chunk by chunk; the
// caller's gzip.Reader pulls from it. A blob whose decompressed size exceeds
// MaxBlobReadBytes yields ErrBlobTooLarge after the limit is crossed, so a
// caller can fall back to the metadata.
func (s *BlobStore) Open(ctx context.Context, sessionID, ref string) (io.ReadCloser, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	sha, err := blobHash(ref)
	if err != nil {
		return nil, err
	}
	path, err := blobPath(sessionID, sha)
	if err != nil {
		return nil, err
	}
	compressed, err := s.openCompressed(path)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrBlobNotFound
		}
		return nil, err
	}
	reader, err := gzip.NewReader(compressed)
	if err != nil {
		_ = compressed.Close()
		return nil, err
	}
	return &boundedBlobReader{compressed: compressed, reader: reader}, nil
}

// openCompressed opens the compressed blob as a stream: a streaming store
// returns a handle, any other store is wrapped over its bytes.
func (s *BlobStore) openCompressed(path string) (io.ReadCloser, error) {
	if streamer, ok := s.files.(StreamReader); ok {
		return streamer.OpenRead(path)
	}
	packed, err := s.files.Read(path)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(packed)), nil
}

// DecodeBlob streams one blob's JSON body into dst with json.Decoder: the
// decoded bytes never sit in memory as one buffer. The limit is
// MaxBlobReadBytes (32MB); past it ErrBlobTooLarge is returned so the caller
// keeps the metadata instead of the body. A blob larger than MaxBlobBytes is
// rejected the same way.
func (s *BlobStore) DecodeBlob(ctx context.Context, sessionID, ref string, dst any) error {
	reader, err := s.Open(ctx, sessionID, ref)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(dst); err != nil {
		if errors.Is(err, ErrBlobTooLarge) {
			return err
		}
		return fmt.Errorf("decode blob %s: %w", ref, err)
	}
	// Drain what is left so the byte count covers the whole body: a document
	// that fits the decoder but exceeds the limit must still be rejected.
	if err := drainBlob(reader); err != nil {
		return err
	}
	return nil
}

func drainBlob(reader io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		_, err := reader.Read(buf)
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
}

// ReadBlob returns one blob's decompressed bytes. The read goes through the
// same bounded reader as the streaming path, so a blob past MaxBlobReadBytes
// yields ErrBlobTooLarge instead of materialising: the caller then keeps the
// metadata. Callers that decode into a structure should prefer DecodeBlob,
// which streams through json.Decoder and never holds the body in one buffer.
func (s *BlobStore) ReadBlob(ctx context.Context, sessionID, ref string) ([]byte, error) {
	reader, err := s.Open(ctx, sessionID, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(reader)
	if errors.Is(err, ErrBlobTooLarge) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// boundedBlobReader caps one decompressed read: past MaxBlobReadBytes it stops
// and reports ErrBlobTooLarge, so a single request's decompression stays bounded
// regardless of how large the blob is.
type boundedBlobReader struct {
	compressed io.Closer
	reader     *gzip.Reader
	read       int64
	closed     bool
}

func (b *boundedBlobReader) Read(p []byte) (int, error) {
	if b.read > MaxBlobReadBytes {
		_ = b.Close()
		return 0, ErrBlobTooLarge
	}
	remaining := MaxBlobReadBytes + 1 - b.read
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := b.reader.Read(p)
	b.read += int64(n)
	if b.read > MaxBlobReadBytes {
		_ = b.Close()
		return n, ErrBlobTooLarge
	}
	return n, err
}

func (b *boundedBlobReader) Close() error {
	if b.closed {
		return nil
	}
	b.closed = true
	err := b.reader.Close()
	if b.compressed != nil {
		if closeErr := b.compressed.Close(); err == nil {
			err = closeErr
		}
	}
	return err
}
