package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// SpeechTool is the Speech tool: text in, an audio file in the workspace out.
//
// It is the mirror of ImageTool: text and a voice go out, a file comes back, and
// the tool reports the path. Audio has no place in the transcript — the model
// cannot listen to it — so the only useful thing to return is where it landed.
type SpeechTool struct {
	workspace workspace.Workspace
	config    types.SpeechToolConfig
	client    *http.Client
	apiKey    string
}

// NewSpeechTool returns nil when there is nothing to call: the section is off, or
// it names no endpoint.
func NewSpeechTool(ws workspace.Workspace, config types.SpeechToolConfig) *SpeechTool {
	if !config.Enabled || strings.TrimSpace(config.BaseURL) == "" || strings.TrimSpace(config.Model) == "" {
		return nil
	}
	timeout := time.Duration(config.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &SpeechTool{
		workspace: ws,
		config:    config,
		client:    &http.Client{Timeout: timeout},
		// ${ENV_VAR} is expanded here rather than at load time so the key never
		// sits in the parsed configuration that the page reads.
		apiKey: os.ExpandEnv(config.APIKey),
	}
}

func (t *SpeechTool) Name() string { return "Speech" }

func (t *SpeechTool) Description() string {
	return "把文本合成语音并保存到工作区，返回音频文件路径。" +
		"适合需要音频产物的场景；生成的是文件，模型自己听不到内容。"
}

func (t *SpeechTool) NeedsApproval() bool { return false }

func (t *SpeechTool) Execution() types.ToolExecutionSpec {
	// Several short utterances may be synthesised at once.
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}

func (t *SpeechTool) Parameters() map[string]any {
	return map[string]any{
		"text": map[string]any{
			"type":        "string",
			"description": "要合成的文本",
			"required":    true,
		},
		"voice": map[string]any{
			"type":        "string",
			"description": "音色：openai 是名字（alloy/nova/…），elevenlabs 是 voice id；留空用配置里的",
		},
		"format": map[string]any{
			"type":        "string",
			"description": "mp3 / wav / opus 等；留空用配置里的",
		},
		"speed": map[string]any{
			"type":        "number",
			"description": "语速，0.25–4.0；留空用服务商默认",
		},
		"output_path": map[string]any{
			"type":        "string",
			"description": "保存路径（相对工作区）；留空写 .agents/data/media/",
		},
	}
}

func (t *SpeechTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	text := strings.TrimSpace(stringParam(params, "text"))
	if text == "" {
		return failure("text is required"), nil
	}
	if t.workspace == nil {
		return failure("workspace is not configured"), nil
	}

	timeout := time.Duration(t.config.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		audio []byte
		err   error
	)
	switch t.config.Provider {
	case "elevenlabs":
		audio, err = t.speakElevenLabs(callCtx, text, params)
	default:
		audio, err = t.speakOpenAI(callCtx, text, params)
	}
	if err != nil {
		return failure(err.Error()), nil
	}
	if len(audio) == 0 {
		return failure("语音服务返回了空音频"), nil
	}

	relPath, err := t.write(audio, params)
	if err != nil {
		return failure(err.Error()), nil
	}

	return &types.ToolResult{
		Success: true,
		Content: fmt.Sprintf("已生成语音（%s，%s，%d KB）：%s",
			t.config.Provider, t.formatParam(params), len(audio)/1024, relPath),
		Metadata: map[string]any{
			"provider": t.config.Provider,
			"model":    t.config.Model,
			"voice":    t.voiceParam(params),
			"format":   t.formatParam(params),
			"bytes":    len(audio),
			"path":     relPath,
		},
	}, nil
}

// speakOpenAI calls the de facto shape: JSON in, audio bytes out.
func (t *SpeechTool) speakOpenAI(ctx context.Context, text string, params map[string]any) ([]byte, error) {
	body := map[string]any{
		"model":           t.config.Model,
		"input":           text,
		"voice":           t.voiceParam(params),
		"response_format": t.formatParam(params),
	}
	if speed := t.speedParam(params); speed > 0 {
		body["speed"] = speed
	}
	if instructions := strings.TrimSpace(t.config.Instructions); instructions != "" {
		body["instructions"] = instructions
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	url := strings.TrimRight(t.config.BaseURL, "/") + "/audio/speech"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if t.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+t.apiKey)
	}
	return t.do(request, ctx)
}

// speakElevenLabs calls its own shape: the voice is a path segment and the key
// travels in xi-api-key, not Authorization.
func (t *SpeechTool) speakElevenLabs(ctx context.Context, text string, params map[string]any) ([]byte, error) {
	voice := t.voiceParam(params)
	if voice == "" {
		return nil, fmt.Errorf("elevenlabs 需要一个 voice id：tools.speech.voice 或调用时传 voice")
	}
	// No speed field: this API has none, and sending an unknown key is rejected.
	body := map[string]any{"text": text, "model_id": t.config.Model}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	// The output format is a query parameter here — codec, sample rate and bit
	// rate in one token — not a body field and not just an Accept header.
	url := strings.TrimRight(t.config.BaseURL, "/") + "/text-to-speech/" + voice
	if format := elevenLabsOutputFormat(t.formatParam(params)); format != "" {
		url += "?output_format=" + format
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "audio/"+t.formatParam(params))
	if t.apiKey != "" {
		request.Header.Set("xi-api-key", t.apiKey)
	}
	return t.do(request, ctx)
}

// elevenLabsOutputFormat translates the format name every other provider uses
// into the codec/sample-rate/bitrate token this one expects.
func elevenLabsOutputFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "mp3":
		return "mp3_44100_128"
	case "wav", "pcm":
		return "pcm_44100"
	case "opus":
		return "opus_48000_128"
	default:
		// Unknown names are left to the provider's default rather than guessed.
		return ""
	}
}

func (t *SpeechTool) do(request *http.Request, ctx context.Context) ([]byte, error) {
	response, err := t.client.Do(request)
	if err != nil {
		// The client's own Timeout and the caller's context both mean "no answer
		// came back"; reporting the transport text for one and our wording for the
		// other makes a slow provider look like a broken configuration.
		if ctx.Err() == context.DeadlineExceeded || isTimeoutErr(err) {
			return nil, fmt.Errorf("语音服务在 %s 内没有返回", time.Duration(t.config.TimeoutMS)*time.Millisecond)
		}
		return nil, fmt.Errorf("语音服务请求失败：%w", err)
	}
	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("读取音频响应失败：%w", err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("语音服务返回 HTTP %d：%s", response.StatusCode, truncateForError(raw))
	}
	return raw, nil
}

// write saves the bytes and returns the relative path. Same rule as Image: an
// existing file is never overwritten.
func (t *SpeechTool) write(audio []byte, params map[string]any) (string, error) {
	relPath := strings.TrimSpace(stringParam(params, "output_path"))
	if relPath == "" {
		relPath = filepath.ToSlash(filepath.Join(".agents", "data", "media",
			fmt.Sprintf("speech-%s.%s", time.Now().Format("20060102-150405"), t.formatParam(params))))
	}

	final, err := t.uniquePath(relPath)
	if err != nil {
		return "", err
	}
	absPath, relResolved, err := t.workspace.ResolvePathForTool(final)
	if err != nil {
		return "", fmt.Errorf("output_path %s: %w", final, err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return "", fmt.Errorf("创建目录失败：%w", err)
	}
	if err := os.WriteFile(absPath, audio, 0o644); err != nil {
		return "", fmt.Errorf("写入音频失败：%w", err)
	}
	return relResolved, nil
}

func (t *SpeechTool) uniquePath(relPath string) (string, error) {
	absPath, _, err := t.workspace.ResolvePathForTool(relPath)
	if err != nil {
		return "", fmt.Errorf("output_path %s: %w", relPath, err)
	}
	if _, statErr := os.Stat(absPath); os.IsNotExist(statErr) {
		return relPath, nil
	}
	extension := filepath.Ext(relPath)
	stem := strings.TrimSuffix(relPath, extension)
	for index := 2; index < 100; index++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, index, extension)
		candidateAbs, _, err := t.workspace.ResolvePathForTool(candidate)
		if err != nil {
			return "", err
		}
		if _, statErr := os.Stat(candidateAbs); os.IsNotExist(statErr) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("无法为 %s 找到可用的文件名", relPath)
}

func isTimeoutErr(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func (t *SpeechTool) voiceParam(params map[string]any) string {
	if voice := strings.TrimSpace(stringParam(params, "voice")); voice != "" {
		return voice
	}
	return strings.TrimSpace(t.config.Voice)
}

func (t *SpeechTool) formatParam(params map[string]any) string {
	if format := strings.TrimSpace(stringParam(params, "format")); format != "" {
		return format
	}
	if format := strings.TrimSpace(t.config.Format); format != "" {
		return format
	}
	return "mp3"
}

func (t *SpeechTool) speedParam(params map[string]any) float64 {
	if raw, ok := params["speed"].(float64); ok && raw > 0 {
		return raw
	}
	return t.config.Speed
}
