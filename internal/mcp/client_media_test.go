package mcp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type recordingMediaStore struct {
	stored []types.MediaAttachment
	err    error
}

func (s *recordingMediaStore) Store(_ context.Context, attachment types.MediaAttachment) (types.MediaAttachment, error) {
	if s.err != nil {
		return types.MediaAttachment{}, s.err
	}
	s.stored = append(s.stored, attachment)
	index := len(s.stored)
	return types.MediaAttachment{
		ID:         fmt.Sprintf("media-%d", index),
		Name:       attachment.Name,
		MIMEType:   attachment.MIMEType,
		Kind:       "image",
		SizeBytes:  int64(len(attachment.DataBase64)),
		SourceType: "stored",
		StorageRef: fmt.Sprintf(".agents/data/uploads/hash-%d", index),
	}, nil
}

func (s *recordingMediaStore) ResolveMedia(context.Context, types.MediaAttachment) ([]byte, error) {
	return nil, nil
}

func pngBlock() contentBlock {
	return contentBlock{
		Type:     "image",
		MimeType: "image/png",
		Data:     base64.StdEncoding.EncodeToString([]byte("png-bytes")),
	}
}

func TestToToolResultStoresImagesAsReferences(t *testing.T) {
	store := &recordingMediaStore{}
	result := callToolResult{Content: []contentBlock{
		pngBlock(),
		{Type: "text", Text: "Captured screenshot (1x1)."},
	}}.toToolResult(context.Background(), "browser", store)

	require.True(t, result.Success)
	require.Equal(t, "Captured screenshot (1x1).", result.Content)
	require.Equal(t, "browser", result.Metadata["mcp_server"])
	require.Len(t, store.stored, 1)
	require.Equal(t, "image", store.stored[0].Kind)
	require.Equal(t, "image/png", store.stored[0].MIMEType)
	require.NotEmpty(t, store.stored[0].DataBase64, "the raw block is what reaches the store")
	require.Len(t, result.Media, 1)
	require.Equal(t, "stored", result.Media[0].SourceType)
	require.NotEmpty(t, result.Media[0].StorageRef)
	require.Empty(t, result.Media[0].DataBase64, "inline bytes must not survive in the result")
}

func TestToToolResultWithoutMediaStoreNotesOmission(t *testing.T) {
	result := callToolResult{Content: []contentBlock{
		pngBlock(),
		{Type: "text", Text: "Captured screenshot."},
	}}.toToolResult(context.Background(), "browser", nil)

	require.True(t, result.Success)
	require.Empty(t, result.Media)
	require.Contains(t, result.Content, "Captured screenshot.")
	require.Contains(t, result.Content, "image omitted")
}

func TestToToolResultNotesStoreFailure(t *testing.T) {
	store := &recordingMediaStore{err: errors.New("disk full")}
	result := callToolResult{Content: []contentBlock{
		pngBlock(),
		{Type: "text", Text: "Captured screenshot."},
	}}.toToolResult(context.Background(), "browser", store)

	require.True(t, result.Success, "a failed store must not fail the tool call")
	require.Empty(t, result.Media)
	require.Contains(t, result.Content, "disk full")
}

func TestToToolResultSkipsOversizedImage(t *testing.T) {
	store := &recordingMediaStore{}
	oversized := strings.Repeat("A", (MaxToolImageBytes/3+1)*4)
	result := callToolResult{Content: []contentBlock{
		{Type: "image", MimeType: "image/png", Data: oversized},
		{Type: "text", Text: "Captured screenshot."},
	}}.toToolResult(context.Background(), "browser", store)

	require.Empty(t, result.Media)
	require.Empty(t, store.stored)
	require.Contains(t, result.Content, "byte limit")
}

func TestToToolResultCapsImagesPerResult(t *testing.T) {
	store := &recordingMediaStore{}
	blocks := make([]contentBlock, 0, MaxToolImagesPerResult+1)
	for i := 0; i < MaxToolImagesPerResult+1; i++ {
		blocks = append(blocks, pngBlock())
	}
	result := callToolResult{Content: blocks}.toToolResult(context.Background(), "browser", store)

	require.Len(t, result.Media, MaxToolImagesPerResult)
	require.Len(t, store.stored, MaxToolImagesPerResult)
	require.Contains(t, result.Content, "omitted")
}

func TestToToolResultDropsImagesOnErrorResult(t *testing.T) {
	store := &recordingMediaStore{}
	result := callToolResult{
		Content: []contentBlock{
			pngBlock(),
			{Type: "text", Text: "something went wrong"},
		},
		IsError: true,
	}.toToolResult(context.Background(), "browser", store)

	require.False(t, result.Success)
	require.Empty(t, result.Media)
	require.Empty(t, store.stored, "a failed result must not persist images")
	require.Contains(t, result.Error, "something went wrong")
	require.Empty(t, result.Content)
}
