package tool

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// imageServer stands in for an images API. It records the request so the test
// can assert the shape the tool sends, and answers with one inline image.
func imageServer(t *testing.T, status int, payload string) (*httptest.Server, *http.Request, *[]byte) {
	t.Helper()
	var seen http.Request
	body := []byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = *r
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		body = raw
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	return server, &seen, &body
}

func imageCapability(baseURL string) []types.CapabilityModel {
	return []types.CapabilityModel{{
		Name: "gpt-image-test", Type: "image", APIFamily: "images",
		BaseURL: baseURL, APIKey: "test-key",
	}}
}

func imagePayload(t *testing.T, content []byte) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"data": []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(content)}},
	})
	require.NoError(t, err)
	return string(encoded)
}

func TestImageToolGeneratesAndSavesAFile(t *testing.T) {
	root := t.TempDir()
	server, request, body := imageServer(t, http.StatusOK, imagePayload(t, []byte("png-bytes")))

	tool := NewImageTool(newTestWorkspace(t, root), imageCapability(server.URL), types.ImageToolConfig{
		Enabled: true, Size: "1024x1024", Format: "png", TimeoutMS: 5000,
	})
	require.NotNil(t, tool)

	result, err := tool.Execute(context.Background(), map[string]any{"prompt": "a lighthouse at dusk"})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)

	// The request is a generation call carrying the model and the prompt.
	require.Equal(t, "/images/generations", request.URL.Path)
	require.Equal(t, "Bearer test-key", request.Header.Get("Authorization"))
	sent := map[string]any{}
	require.NoError(t, json.Unmarshal(*body, &sent))
	require.Equal(t, "gpt-image-test", sent["model"])
	require.Equal(t, "a lighthouse at dusk", sent["prompt"])
	require.Equal(t, "1024x1024", sent["size"])

	// The result names a path, and the bytes are actually there: handing back a
	// path instead of the image only works if the file exists.
	relPath, _ := result.Metadata["path"].(string)
	require.Contains(t, relPath, ".agents/data/media/")
	saved, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relPath)))
	require.NoError(t, err)
	require.Equal(t, []byte("png-bytes"), saved)
	require.Contains(t, result.Content, relPath)
}

func TestImageToolEditsWithMultipart(t *testing.T) {
	root := t.TempDir()
	sourcePath := filepath.Join(root, "logo.png")
	require.NoError(t, os.WriteFile(sourcePath, []byte("source-image"), 0o644))

	server, request, body := imageServer(t, http.StatusOK, imagePayload(t, []byte("edited-bytes")))

	tool := NewImageTool(newTestWorkspace(t, root), imageCapability(server.URL), types.ImageToolConfig{
		Enabled: true, TimeoutMS: 5000,
	})
	require.NotNil(t, tool)

	result, err := tool.Execute(context.Background(), map[string]any{
		"prompt": "give it a transparent background",
		"action": "edit",
		"source": "logo.png",
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)

	// The edit surface takes a file part, not base64 inside JSON.
	require.Equal(t, "/images/edits", request.URL.Path)
	require.Contains(t, request.Header.Get("Content-Type"), "multipart/form-data")
	require.Contains(t, string(*body), "give it a transparent background")
	require.Contains(t, string(*body), "source-image")

	relPath, _ := result.Metadata["path"].(string)
	saved, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relPath)))
	require.NoError(t, err)
	require.Equal(t, []byte("edited-bytes"), saved)
}

// TestImageToolNeverOverwritesAnExistingFile: a second generation has to land in
// a second file, or the first image disappears from under whatever turn still
// refers to it.
func TestImageToolNeverOverwritesAnExistingFile(t *testing.T) {
	root := t.TempDir()
	server, _, _ := imageServer(t, http.StatusOK, imagePayload(t, []byte("second")))

	tool := NewImageTool(newTestWorkspace(t, root), imageCapability(server.URL), types.ImageToolConfig{
		Enabled: true, TimeoutMS: 5000,
	})
	require.NotNil(t, tool)

	first, err := tool.Execute(context.Background(), map[string]any{
		"prompt": "x", "output_path": "out/hero.png",
	})
	require.NoError(t, err)
	require.Equal(t, "out/hero.png", first.Metadata["path"])

	second, err := tool.Execute(context.Background(), map[string]any{
		"prompt": "x", "output_path": "out/hero.png",
	})
	require.NoError(t, err)
	require.Equal(t, "out/hero-2.png", second.Metadata["path"])
}

func TestImageToolIsAbsentWithoutAnImageModel(t *testing.T) {
	// Chat-only catalog: nothing to call, so the tool must not be registered.
	chatOnly := []types.CapabilityModel{{Name: "some-chat", Type: "chat", BaseURL: "https://api.example.com/v1"}}
	require.Nil(t, NewImageTool(newTestWorkspace(t, t.TempDir()), chatOnly, types.ImageToolConfig{Enabled: true}))

	// Disabled in settings: same outcome.
	require.Nil(t, NewImageTool(newTestWorkspace(t, t.TempDir()), imageCapability("https://api.example.com/v1"),
		types.ImageToolConfig{}))
}

func TestImageToolReportsProviderFailure(t *testing.T) {
	server, _, _ := imageServer(t, http.StatusUnauthorized, `{"error":{"message":"invalid key"}}`)

	tool := NewImageTool(newTestWorkspace(t, t.TempDir()), imageCapability(server.URL), types.ImageToolConfig{
		Enabled: true, TimeoutMS: 5000,
	})
	require.NotNil(t, tool)

	result, err := tool.Execute(context.Background(), map[string]any{"prompt": "x"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "401")
}

func TestImageToolRequiresPrompt(t *testing.T) {
	tool := NewImageTool(newTestWorkspace(t, t.TempDir()), imageCapability("https://api.example.com/v1"),
		types.ImageToolConfig{Enabled: true, TimeoutMS: 5000})
	require.NotNil(t, tool)

	result, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "prompt")
}
