package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// ModelImageSupport is an optional provider capability: whether the model
// selected by config accepts image content parts. A provider that does not
// implement it is treated as accepting images, the same default the request
// converters apply when a profile leaves supportsImages unset.
type ModelImageSupport interface {
	SupportsImages(config types.ModelConfig) bool
}

func (t *TurnLoop) modelAcceptsImages(config types.ModelConfig) bool {
	if support, ok := t.model.(ModelImageSupport); ok {
		return support.SupportsImages(config)
	}
	return true
}

// toolResultImages returns the stored image references a tool result carries.
// Entries that are not stored references (no storage_ref, or an inline source)
// are skipped: only references may reach a model request or a transcript.
func toolResultImages(result *types.ToolResult) []types.MediaAttachment {
	if result == nil || len(result.Media) == 0 {
		return nil
	}
	images := make([]types.MediaAttachment, 0, len(result.Media))
	for _, media := range result.Media {
		if !strings.EqualFold(strings.TrimSpace(media.Kind), "image") {
			continue
		}
		if media.StorageRef == "" {
			continue
		}
		if media.SourceType != "" && !strings.EqualFold(media.SourceType, "stored") {
			continue
		}
		media.Kind = "image"
		media.DataBase64 = ""
		images = append(images, media)
	}
	return images
}

func imageContentParts(images []types.MediaAttachment) []types.ContentPart {
	parts := make([]types.ContentPart, 0, len(images))
	for index := range images {
		media := images[index]
		parts = append(parts, types.ContentPart{Type: "image", Media: &media})
	}
	return parts
}

// degradedToolResultContent notes images the selected model cannot see, so
// the model knows something was returned and omitted rather than missing it.
func degradedToolResultContent(content string, count int) string {
	note := fmt.Sprintf("[%d image(s) omitted: the selected model does not accept image input]", count)
	if content == "" {
		return note
	}
	return content + "\n" + note
}

func toolImageMessageContent(toolName string) string {
	if toolName == "" {
		return "Images returned by tool call:"
	}
	return fmt.Sprintf("Images returned by tool %q:", toolName)
}

// appendToolResultImageMessage adds the user message carrying images a tool
// returned.
//
// Images travel as a user message after the tool results, never inside the
// tool message: OpenAI Chat accepts only text on a tool message, and a strict
// provider rejects another role interleaved between an assistant tool_calls
// message and its tool results.
func appendToolResultImageMessage(ctx context.Context, cm *MessageContextManager, toolName string, images []types.MediaAttachment) error {
	if len(images) == 0 {
		return nil
	}
	if err := cm.AddMessageContext(ctx, types.Message{
		Role:    "user",
		Content: toolImageMessageContent(toolName),
		Parts:   imageContentParts(images),
	}); err != nil {
		return err
	}
	cm.TrimImageHistory(DefaultMaxContextImages)
	return nil
}

// pendingToolImages is one tool call's images waiting until the whole batch
// has written its tool messages.
type pendingToolImages struct {
	toolName string
	images   []types.MediaAttachment
}

// appendPendingToolImages writes one user message carrying the images of a
// tool batch after all tool results are in the conversation. Interleaving them
// between tool messages would break the tool_calls pairing strict providers
// enforce.
func appendPendingToolImages(ctx context.Context, cm *MessageContextManager, pending []pendingToolImages) error {
	if len(pending) == 0 {
		return nil
	}
	parts := make([]types.ContentPart, 0, len(pending))
	names := make([]string, 0, len(pending))
	for _, item := range pending {
		if len(item.images) == 0 {
			continue
		}
		if item.toolName != "" && !containsString(names, item.toolName) {
			names = append(names, item.toolName)
		}
		parts = append(parts, imageContentParts(item.images)...)
	}
	if len(parts) == 0 {
		return nil
	}
	content := "Images returned by tool call:"
	if len(names) > 0 {
		content = fmt.Sprintf("Images returned by tools %s:", strings.Join(names, ", "))
	}
	if err := cm.AddMessageContext(ctx, types.Message{
		Role:    "user",
		Content: content,
		Parts:   parts,
	}); err != nil {
		return err
	}
	cm.TrimImageHistory(DefaultMaxContextImages)
	return nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// toolResultImageMessage rebuilds the user image message from a replayed
// tool_call.completed payload. The payload carries references only; a payload
// without usable references yields no message.
func toolResultImageMessage(payload map[string]any) (types.Message, bool) {
	if payload == nil {
		return types.Message{}, false
	}
	raw, ok := payload["media"]
	if !ok || raw == nil {
		return types.Message{}, false
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return types.Message{}, false
	}
	var refs []mediaEventRef
	if err := json.Unmarshal(encoded, &refs); err != nil || len(refs) == 0 {
		return types.Message{}, false
	}
	images := make([]types.MediaAttachment, 0, len(refs))
	for _, ref := range refs {
		if ref.StorageRef == "" {
			continue
		}
		kind := ref.Kind
		if kind == "" {
			kind = "image"
		}
		if !strings.EqualFold(kind, "image") {
			continue
		}
		images = append(images, types.MediaAttachment{
			ID:         ref.ID,
			MIMEType:   ref.MIMEType,
			Kind:       "image",
			SizeBytes:  ref.SizeBytes,
			SHA256:     ref.SHA256,
			SourceType: "stored",
			StorageRef: ref.StorageRef,
		})
	}
	if len(images) == 0 {
		return types.Message{}, false
	}
	return types.Message{
		Role:    "user",
		Content: toolImageMessageContent(payloadString(payload, "tool_name")),
		Parts:   imageContentParts(images),
	}, true
}
