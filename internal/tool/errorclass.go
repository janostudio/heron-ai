package tool

import (
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// ClassifyToolError delegates to the shared vocabulary in pkg/types so the
// script sandbox can classify a wrapped inner error without importing this
// package (tool imports script, not the other way round).
func ClassifyToolError(message string) types.ToolErrorClass {
	return types.ClassifyToolError(message)
}

// applyResultClassification fills the error envelope on a failed result at the
// executor boundary: every tool call passes through here, so a tool that
// builds its own failure result gets the class without having to know the
// vocabulary.
func applyResultClassification(result *types.ToolResult) {
	if result == nil || result.Success {
		return
	}
	if result.ErrorClass == "" {
		if result.Refused {
			result.ErrorClass = types.ToolErrorPermission
		} else {
			result.ErrorClass = ClassifyToolError(result.Error)
		}
	}
	if result.ErrorClass == types.ToolErrorTransient {
		result.Retryable = true
	}
}

// truncatedNotice is the one wording every tool uses when its output was cut
// at the configured limit. The notice tells the model that the result is
// partial and names the generic ways to get the rest, so a truncated answer
// does not read as a complete one.
const truncatedNotice = "\n[output truncated at the configured limit — narrow the request " +
	"(a shorter line range or file section, a filter, or a larger result-size parameter) to see the rest]"

// appendTruncationNotice makes truncation visible in the content the model
// reads. Tools report it in Metadata["truncated"]; without this projection the
// model only sees an abruptly ending result and cannot tell it is partial.
func appendTruncationNotice(result *types.ToolResult) {
	if result == nil || result.Metadata == nil {
		return
	}
	truncated, _ := result.Metadata["truncated"].(bool)
	if !truncated || strings.Contains(result.Content, "output truncated") {
		return
	}
	result.Content += truncatedNotice
}
