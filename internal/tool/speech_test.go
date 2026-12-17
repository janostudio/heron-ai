package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// speechServer records the request and answers with audio bytes.
func speechServer(t *testing.T, status int, body []byte) (*httptest.Server, *http.Request, *[]byte) {
	t.Helper()
	var seen http.Request
	var captured []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = *r
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		captured = raw
		if status >= http.StatusOK && status < http.StatusMultipleChoices {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.WriteHeader(status)
			_, _ = w.Write(body)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server, &seen, &captured
}

// TestSpeechToolUsesTheOpenAIShape covers the de facto contract: JSON in, audio
// bytes out, and a path rather than audio in the result.
func TestSpeechToolUsesTheOpenAIShape(t *testing.T) {
	root := t.TempDir()
	server, request, body := speechServer(t, http.StatusOK, []byte("mp3-bytes"))

	executor := NewSpeechTool(newTestWorkspace(t, root), types.SpeechToolConfig{
		Enabled: true, Provider: "openai", BaseURL: server.URL,
		Model: "tts-test", Voice: "nova", Format: "mp3", TimeoutMS: 5000,
	})
	require.NotNil(t, executor)

	result, err := executor.Execute(context.Background(), map[string]any{"text": "hello there"})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)

	require.Equal(t, "/audio/speech", request.URL.Path)
	sent := map[string]any{}
	require.NoError(t, json.Unmarshal(*body, &sent))
	require.Equal(t, "tts-test", sent["model"])
	require.Equal(t, "hello there", sent["input"])
	require.Equal(t, "nova", sent["voice"])
	require.Equal(t, "mp3", sent["response_format"])

	relPath, _ := result.Metadata["path"].(string)
	require.Contains(t, relPath, ".agents/data/media/")
	saved, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relPath)))
	require.NoError(t, err)
	require.Equal(t, []byte("mp3-bytes"), saved)
}

// TestSpeechToolUsesTheElevenLabsShape: a different path, a different auth header
// and a different field name. Sending the OpenAI body here would 400.
func TestSpeechToolUsesTheElevenLabsShape(t *testing.T) {
	root := t.TempDir()
	server, request, body := speechServer(t, http.StatusOK, []byte("audio"))

	executor := NewSpeechTool(newTestWorkspace(t, root), types.SpeechToolConfig{
		Enabled: true, Provider: "elevenlabs", BaseURL: server.URL,
		Model: "eleven_v4", Voice: "voice-id", Format: "mp3", TimeoutMS: 5000,
	})
	require.NotNil(t, executor)

	result, err := executor.Execute(context.Background(), map[string]any{"text": "你好"})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)

	require.Equal(t, "/text-to-speech/voice-id", request.URL.Path)
	require.Equal(t, "mp3_44100_128", request.URL.Query().Get("output_format"))
	sent := map[string]any{}
	require.NoError(t, json.Unmarshal(*body, &sent))
	require.Equal(t, "你好", sent["text"])
	require.Equal(t, "eleven_v4", sent["model_id"])
}

func TestSpeechToolSendsTheBearerToken(t *testing.T) {
	root := t.TempDir()
	server, request, _ := speechServer(t, http.StatusOK, []byte("audio"))
	t.Setenv("SPEECH_TEST_KEY", "sk-test")

	executor := NewSpeechTool(newTestWorkspace(t, root), types.SpeechToolConfig{
		Enabled: true, BaseURL: server.URL, Model: "tts-test", Voice: "alloy",
		APIKey: "${SPEECH_TEST_KEY}", Format: "mp3", TimeoutMS: 5000,
	})
	require.NotNil(t, executor)

	_, err := executor.Execute(context.Background(), map[string]any{"text": "hi"})
	require.NoError(t, err)
	require.Equal(t, "Bearer sk-test", request.Header.Get("Authorization"))
}

func TestSpeechToolIsAbsentWithoutAnEndpointOrModel(t *testing.T) {
	workspace := newTestWorkspace(t, t.TempDir())
	require.Nil(t, NewSpeechTool(workspace, types.SpeechToolConfig{Enabled: true}))
	require.Nil(t, NewSpeechTool(workspace, types.SpeechToolConfig{}))
	// No model means no way to name the voice model: a request would 404 on the
	// first call, so the tool stays absent instead of failing later.
	require.Nil(t, NewSpeechTool(workspace, types.SpeechToolConfig{
		Enabled: true, BaseURL: "https://api.example.com/v1", Format: "mp3",
	}))
}

func TestSpeechToolRequiresText(t *testing.T) {
	executor := NewSpeechTool(newTestWorkspace(t, t.TempDir()), types.SpeechToolConfig{
		Enabled: true, BaseURL: "https://api.example.com/v1", Model: "tts-test", Format: "mp3", TimeoutMS: 5000,
	})
	require.NotNil(t, executor)

	result, err := executor.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "text")
}

func TestSpeechToolReportsProviderFailure(t *testing.T) {
	server, _, _ := speechServer(t, http.StatusUnauthorized, []byte(`{"error":{"message":"bad key"}}`))
	executor := NewSpeechTool(newTestWorkspace(t, t.TempDir()), types.SpeechToolConfig{
		Enabled: true, BaseURL: server.URL, Model: "tts-test", Voice: "alloy",
		Format: "mp3", TimeoutMS: 5000,
	})
	require.NotNil(t, executor)

	result, err := executor.Execute(context.Background(), map[string]any{"text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "401")
}

// TestSpeechToolNeverOverwrites is the same rule Image follows: a second render
// must not replace the first file while something still refers to it.
func TestSpeechToolNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	server, _, _ := speechServer(t, http.StatusOK, []byte("audio"))
	executor := NewSpeechTool(newTestWorkspace(t, root), types.SpeechToolConfig{
		Enabled: true, BaseURL: server.URL, Model: "tts-test", Voice: "alloy",
		Format: "mp3", TimeoutMS: 5000,
	})
	require.NotNil(t, executor)

	first, err := executor.Execute(context.Background(), map[string]any{
		"text": "hi", "output_path": "out/line.mp3",
	})
	require.NoError(t, err)
	require.Equal(t, "out/line.mp3", first.Metadata["path"])

	second, err := executor.Execute(context.Background(), map[string]any{
		"text": "hi", "output_path": "out/line.mp3",
	})
	require.NoError(t, err)
	require.Equal(t, "out/line-2.mp3", second.Metadata["path"])
}

// TestSpeechToolMapsTheFormatToken: ElevenLabs takes codec_sample_rate_bitrate in
// a query parameter, so a name that arrives as "wav" has to become "pcm_44100".
func TestSpeechToolMapsTheFormatToken(t *testing.T) {
	cases := map[string]string{
		"mp3":  "mp3_44100_128",
		"wav":  "pcm_44100",
		"pcm":  "pcm_44100",
		"opus": "opus_48000_128",
		// An unknown name is left to the provider default rather than guessed.
		"flac": "",
	}
	for format, want := range cases {
		server, request, _ := speechServer(t, http.StatusOK, []byte("audio"))
		executor := NewSpeechTool(newTestWorkspace(t, t.TempDir()), types.SpeechToolConfig{
			Enabled: true, Provider: "elevenlabs", BaseURL: server.URL,
			Model: "eleven_v4", Voice: "voice-id", Format: format, TimeoutMS: 5000,
		})
		require.NotNil(t, executor)

		_, err := executor.Execute(context.Background(), map[string]any{"text": "hi"})
		require.NoError(t, err)
		require.Equal(t, want, request.URL.Query().Get("output_format"), "format %q", format)
	}
}

// TestSpeechToolTimesOutRatherThanHanging keeps a stuck provider from holding the
// turn open.
func TestSpeechToolTimesOutRatherThanHanging(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte("audio"))
	}))
	t.Cleanup(server.Close)

	executor := NewSpeechTool(newTestWorkspace(t, t.TempDir()), types.SpeechToolConfig{
		Enabled: true, BaseURL: server.URL, Model: "tts-test", Voice: "alloy",
		Format: "mp3", TimeoutMS: 50,
	})
	require.NotNil(t, executor)

	result, err := executor.Execute(context.Background(), map[string]any{"text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "没有返回", "the client's own timeout reads like a timeout, not a transport error")
}

// Concurrent calls that resolve to the same output name must each keep their
// own file: the reservation is atomic, so one writer moves to the next suffix
// instead of replacing what another writer just created.
func TestSpeechToolConcurrentWritesNeverOverwriteEachOther(t *testing.T) {
	root := t.TempDir()
	executor := NewSpeechTool(newTestWorkspace(t, root), types.SpeechToolConfig{
		Enabled: true, BaseURL: "https://api.example.com/v1", Model: "tts-test",
		Format: "mp3", TimeoutMS: 5000,
	})
	require.NotNil(t, executor)

	const writers = 8
	paths := make([]string, writers)
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for index := 0; index < writers; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			rel, err := executor.write([]byte(fmt.Sprintf("audio-%d", index)), map[string]any{
				"output_path": "out/line.mp3",
			})
			if err != nil {
				errs <- err
				return
			}
			paths[index] = rel
		}(index)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	seen := map[string]bool{}
	for _, rel := range paths {
		require.NotEmpty(t, rel)
		require.False(t, seen[rel], "two concurrent writes resolved to %s", rel)
		seen[rel] = true
		saved, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		require.NoError(t, err)
		require.Contains(t, string(saved), "audio-")
	}
}
