package tool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ImageTool generates or edits one image and writes it into the workspace.
//
// It returns a path, not bytes. The agent already knows how to look at a file it
// can read, so handing back a path keeps the image out of the conversation
// transcript and lets the next turn decide whether to open it — the same shape
// the MCP image servers settled on. It also keeps this tool out of the message
// pipeline: no new content type, no new way for a tool result to carry media.
type ImageTool struct {
	workspace workspace.Workspace
	model     types.CapabilityModel
	config    types.ImageToolConfig
	client    *http.Client
}

// NewImageTool returns nil when there is nothing to call: the section is off, or
// the catalog offered no image model on a known surface. A registered tool that
// can never succeed is worse than an absent one, because the model will keep
// trying it.
func NewImageTool(ws workspace.Workspace, capabilities []types.CapabilityModel, config types.ImageToolConfig) *ImageTool {
	if !config.Enabled {
		return nil
	}
	model, ok := pickImageModel(capabilities, config.Model)
	if !ok {
		return nil
	}
	timeout := time.Duration(config.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return &ImageTool{
		workspace: ws,
		model:     model,
		config:    config,
		client:    &http.Client{Timeout: timeout},
	}
}

// pickImageModel resolves "which image model" once, at build time.
//
// An empty config names the first image model the catalog offered, which is what
// a deployment wants until it has an opinion. An explicit name has to be an image
// model: naming a chat model here would send a generation request to a chat
// endpoint.
func pickImageModel(capabilities []types.CapabilityModel, want string) (types.CapabilityModel, bool) {
	want = strings.TrimSpace(want)
	for _, capability := range capabilities {
		if capability.Type != "image" || capability.BaseURL == "" {
			continue
		}
		if want == "" || capability.Name == want {
			return capability, true
		}
	}
	return types.CapabilityModel{}, false
}

func (t *ImageTool) Name() string { return "Image" }

func (t *ImageTool) Description() string {
	return "生成或编辑图片并保存到工作区，返回文件路径（可用 Read 查看）。每次调用会在图片服务商产生费用。"
}

func (t *ImageTool) NeedsApproval() bool { return true }

// Execution: serial and restart-unsafe. Two concurrent generations would write
// the same directory, and a restart mid-call has already been billed.
func (t *ImageTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

func (t *ImageTool) Parameters() map[string]any {
	return map[string]any{
		"prompt": map[string]any{
			"type":        "string",
			"description": "想要的画面或修改说明",
			"required":    true,
		},
		"action": map[string]any{
			"type":        "string",
			"description": "generate 生成新图（默认），edit 修改 source 指向的图片",
			"enum":        []string{"generate", "edit"},
		},
		"source": map[string]any{
			"type":        "string",
			"description": "action=edit 时的源图路径（相对工作区）",
		},
		"size": map[string]any{
			"type":        "string",
			"description": "尺寸，如 1024x1024；默认取值见配置",
		},
		"quality": map[string]any{
			"type":        "string",
			"description": "low / medium / high，留空用服务商默认",
			"enum":        []string{"low", "medium", "high"},
		},
		"output_path": map[string]any{
			"type":        "string",
			"description": "保存路径（相对工作区）；留空则写入 .agents/data/media/",
		},
	}
}

func (t *ImageTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	prompt := strings.TrimSpace(stringParam(params, "prompt"))
	if prompt == "" {
		return failure("prompt is required"), nil
	}
	if t.workspace == nil {
		return failure("workspace is not configured"), nil
	}

	action := strings.ToLower(strings.TrimSpace(stringParam(params, "action")))
	if action == "" {
		action = "generate"
	}
	if action != "generate" && action != "edit" {
		return failure("action must be generate or edit"), nil
	}

	timeout := time.Duration(t.config.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		data []byte
		err  error
	)
	switch action {
	case "edit":
		source := strings.TrimSpace(stringParam(params, "source"))
		if source == "" {
			return failure("source is required when action=edit"), nil
		}
		data, err = t.edit(callCtx, prompt, source, params)
	default:
		data, err = t.generate(callCtx, prompt, params)
	}
	if err != nil {
		return failure(err.Error()), nil
	}

	relPath, err := t.write(data, action, params)
	if err != nil {
		return failure(err.Error()), nil
	}

	format := t.outputFormat(params)
	return &types.ToolResult{
		Success: true,
		Content: fmt.Sprintf("已%s图片（%s，%s，%d KB）：%s（可用 Read 查看）",
			actionLabel(action), t.sizeParam(params), format, len(data)/1024, relPath),
		Metadata: map[string]any{
			"model":  t.model.Name,
			"action": action,
			"size":   t.sizeParam(params),
			"format": format,
			"bytes":  len(data),
			"path":   relPath,
		},
	}, nil
}

func actionLabel(action string) string {
	if action == "edit" {
		return "修改"
	}
	return "生成"
}

func (t *ImageTool) sizeParam(params map[string]any) string {
	if size := strings.TrimSpace(stringParam(params, "size")); size != "" {
		return size
	}
	if size := strings.TrimSpace(t.config.Size); size != "" {
		return size
	}
	return "1024x1024"
}

func (t *ImageTool) outputFormat(params map[string]any) string {
	if format := strings.TrimSpace(stringParam(params, "format")); format != "" {
		return format
	}
	if format := strings.TrimSpace(t.config.Format); format != "" {
		return format
	}
	return "png"
}

func (t *ImageTool) qualityParam(params map[string]any) string {
	if quality := strings.TrimSpace(stringParam(params, "quality")); quality != "" {
		return quality
	}
	return strings.TrimSpace(t.config.Quality)
}

// generate calls the text-to-image surface.
func (t *ImageTool) generate(ctx context.Context, prompt string, params map[string]any) ([]byte, error) {
	body := map[string]any{
		"model":  t.model.Name,
		"prompt": prompt,
		"size":   t.sizeParam(params),
	}
	if quality := t.qualityParam(params); quality != "" {
		body["quality"] = quality
	}
	if format := t.outputFormat(params); format != "" {
		body["output_format"] = format
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return t.post(ctx, "/images/generations", "application/json", bytes.NewReader(payload))
}

// edit calls the image-editing surface, which is multipart: the source image
// travels as a file part, not as base64 inside JSON.
func (t *ImageTool) edit(ctx context.Context, prompt, source string, params map[string]any) ([]byte, error) {
	absPath, relPath, err := t.workspace.ResolvePathForTool(source)
	if err != nil {
		return nil, fmt.Errorf("source %s: %w", source, err)
	}
	sourceData, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("read source %s: %w", relPath, err)
	}

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	if err := writer.WriteField("model", t.model.Name); err != nil {
		return nil, err
	}
	if err := writer.WriteField("prompt", prompt); err != nil {
		return nil, err
	}
	if err := writer.WriteField("size", t.sizeParam(params)); err != nil {
		return nil, err
	}
	if quality := t.qualityParam(params); quality != "" {
		if err := writer.WriteField("quality", quality); err != nil {
			return nil, err
		}
	}
	part, err := writer.CreateFormFile("image", filepath.Base(relPath))
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(sourceData); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return t.post(ctx, "/images/edits", writer.FormDataContentType(), &buffer)
}

func (t *ImageTool) post(ctx context.Context, path, contentType string, body io.Reader) ([]byte, error) {
	url := strings.TrimRight(t.model.BaseURL, "/") + path
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", contentType)
	if t.model.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+t.model.APIKey)
	}

	response, err := t.client.Do(request)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("图片服务在 %s 内没有返回；可重试或换更快的模型", time.Duration(t.config.TimeoutMS)*time.Millisecond)
		}
		return nil, fmt.Errorf("图片服务请求失败：%w", err)
	}
	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("读取图片响应失败：%w", err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("图片服务返回 HTTP %d：%s", response.StatusCode, truncateForError(raw))
	}

	var decoded struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("图片响应无法解析：%w", err)
	}
	if decoded.Error != nil && decoded.Error.Message != "" {
		return nil, fmt.Errorf("图片服务报错：%s", decoded.Error.Message)
	}
	if len(decoded.Data) == 0 {
		return nil, fmt.Errorf("图片服务没有返回图片")
	}

	entry := decoded.Data[0]
	if entry.B64JSON != "" {
		return base64.StdEncoding.DecodeString(entry.B64JSON)
	}
	if entry.URL != "" {
		return t.download(ctx, entry.URL)
	}
	return nil, fmt.Errorf("图片响应既没有 b64_json 也没有 url")
}

// download fetches a hosted image. Not every provider returns bytes inline.
func (t *ImageTool) download(ctx context.Context, url string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := t.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("下载图片失败：%w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("下载图片返回 HTTP %d", response.StatusCode)
	}
	return io.ReadAll(io.LimitReader(response.Body, 64<<20))
}

// write saves the bytes into the workspace and returns the relative path.
//
// An existing file is never overwritten: a second generation with the same
// prompt has to produce a second file, or the first image silently disappears
// from under whatever turn is still referring to it.
func (t *ImageTool) write(data []byte, action string, params map[string]any) (string, error) {
	relPath := strings.TrimSpace(stringParam(params, "output_path"))
	if relPath == "" {
		relPath = filepath.ToSlash(filepath.Join(".agents", "data", "media",
			fmt.Sprintf("%s-%s.%s", action, time.Now().Format("20060102-150405"), t.outputFormat(params))))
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
	if err := os.WriteFile(absPath, data, 0o644); err != nil {
		return "", fmt.Errorf("写入图片失败：%w", err)
	}
	return relResolved, nil
}

// uniquePath appends -2, -3 … until the name is free.
func (t *ImageTool) uniquePath(relPath string) (string, error) {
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

func failure(message string) *types.ToolResult {
	return &types.ToolResult{Success: false, Error: message, Content: message}
}

// truncateForError keeps a provider's HTML error page out of the transcript.
func truncateForError(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	if len(text) > 300 {
		return text[:300] + "…"
	}
	return text
}
