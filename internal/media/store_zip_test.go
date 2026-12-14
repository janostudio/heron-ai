package media

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// application/zip must be accepted by the default limits so packaged archives
// can be stored and forwarded as regular files.
func TestDefaultLimitsAllowZipArchive(t *testing.T) {
	store := NewFileStore(storage.NewFileStore(t.TempDir()), Limits{MaxBytes: 1024})

	attachment, err := store.Store(context.Background(), types.MediaAttachment{
		Name:       "bundle.zip",
		Kind:       "file",
		MIMEType:   "application/zip",
		SourceType: "base64",
		DataBase64: base64.StdEncoding.EncodeToString([]byte("zip-fixture")),
	})
	require.NoError(t, err)
	require.Equal(t, "application/zip", attachment.MIMEType)
	require.Equal(t, "file", attachment.Kind)
	require.Equal(t, "stored", attachment.SourceType)
	require.Equal(t, int64(len("zip-fixture")), attachment.SizeBytes)
}

// Non-whitelisted binary types stay rejected with the original message, so
// adding zip does not turn the defaults into an open allow-list.
func TestDefaultLimitsStillRejectNonWhitelistedBinary(t *testing.T) {
	store := NewFileStore(storage.NewFileStore(t.TempDir()), Limits{MaxBytes: 1024})

	_, err := store.Store(context.Background(), types.MediaAttachment{
		MIMEType:   "application/x-msdownload",
		SourceType: "base64",
		DataBase64: base64.StdEncoding.EncodeToString([]byte("exe-fixture")),
	})
	require.EqualError(t, err, "media MIME type \"application/x-msdownload\" is not allowed")
}

// Pre-existing default entries must keep working unchanged.
func TestDefaultLimitsKeepExistingEntries(t *testing.T) {
	store := &FileStore{limits: (Limits{}).withDefaults()}

	existing := []string{
		"application/pdf", "application/json", "application/rtf", "application/msword",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"application/vnd.ms-excel",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"application/vnd.ms-powerpoint",
		"application/vnd.openxmlformats-officedocument.presentationml.presentation",
		"text/plain", "text/markdown", "text/csv",
		"image/jpeg", "image/png", "image/gif", "image/webp", "image/bmp",
		"audio/mpeg", "audio/wav", "audio/ogg",
		"video/mp4", "video/webm",
	}
	for _, mime := range existing {
		require.True(t, store.allowedMIME(mime), "mime %q", mime)
	}
	require.Len(t, store.limits.AllowedMIME, 23)
	require.True(t, store.allowedMIME("application/zip"))
}
