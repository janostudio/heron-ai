package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// buildModelRequestStats creates a privacy-preserving summary of the exact
// message/tool payload that is about to be sent to a provider. Hashes allow
// cache-prefix analysis without persisting prompt contents.
func buildModelRequestStats(
	round int,
	messages []types.Message,
	tools []types.JSONSchema,
	estimatedTokens int,
	compacted bool,
) types.ModelRequestStats {
	stats := types.ModelRequestStats{
		Round:                 round,
		MessageCount:          len(messages),
		ToolSchemaCount:       len(tools),
		EstimatedPromptTokens: estimatedTokens,
		PromptHash: hashJSON(struct {
			Messages []types.Message    `json:"messages"`
			Tools    []types.JSONSchema `json:"tools"`
		}{Messages: messages, Tools: tools}),
		StablePrefixHash: hashJSON(struct {
			Messages []types.Message    `json:"messages"`
			Tools    []types.JSONSchema `json:"tools"`
		}{
			Messages: stablePrefix(messages),
			Tools:    tools,
		}),
		ToolSchemaHash: hashJSON(tools),
		// -1 means only appends; it is also the value when there is nothing to
		// compare against yet.
		FirstDiffIndex: -1,
		Compacted:      compacted,
	}

	for _, message := range messages {
		charCount := utf8.RuneCountInString(message.Content)
		stats.MediaPartCount += len(message.Parts)
		switch message.Role {
		case "system":
			stats.SystemChars += charCount
		case "user":
			stats.UserChars += charCount
		case "assistant":
			stats.AssistantChars += charCount
		case "tool":
			stats.ToolMessageChars += charCount
		}
	}
	return stats
}

// compareRequestPrefix compares two requests message by message, on the
// serialized bytes the provider receives: that is what a prefix cache
// matches. It returns the number of leading messages that are identical, and
// the index of the first one that differs — or -1 when the current request
// only appends to the previous one.
func compareRequestPrefix(previous, current []types.Message) (int, int) {
	limit := len(previous)
	if len(current) < limit {
		limit = len(current)
	}
	common := 0
	for common < limit && sameMessageBytes(previous[common], current[common]) {
		common++
	}
	if common == len(previous) {
		return common, -1
	}
	return common, common
}

func sameMessageBytes(a, b types.Message) bool {
	if a.Role != b.Role || a.Content != b.Content || a.ToolCallID != b.ToolCallID || a.ToolName != b.ToolName {
		return false
	}
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(left) == string(right)
}

func stablePrefix(messages []types.Message) []types.Message {
	var prefix []types.Message
	for _, message := range messages {
		if message.Role != "system" {
			break
		}
		prefix = append(prefix, message)
	}
	return prefix
}

func hashJSON(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
