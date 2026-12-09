package view

import (
	"bytes"
	"encoding/json"
	"go/format"
	"path/filepath"
	"strings"
)

// Display formatting is a view, never a write: the answer carries the laid-out
// text and the page says so. The cost is that line numbers describe the
// formatted text, not the bytes on disk — which is why the answer repeats the
// file's own line count beside it instead of hiding the difference.
const (
	previewFormatMaxBytes = 2 << 20 // the whole file has to be valid before it can be reformatted
	previewFormatMaxLines = 4000    // a formatted 20k-line document is not readable in a panel anyway
)

type formattedPreview struct {
	Content     string
	LineCount   int
	SourceLines int
	Truncated   bool
	Reason      string
}

// previewFormattable answers whether a formatter exists for this name, so the
// page can offer the toggle only where it would do something.
func previewFormattable(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json", ".go":
		return true
	}
	return false
}

// formatPreview lays a file out for reading. Both formatters are whitespace-only:
// json.Indent preserves key order and the exact spelling of numbers, and gofmt is
// the same printer the toolchain uses, so no value is ever re-rendered.
func formatPreview(path string, raw []byte) (formattedPreview, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		var out bytes.Buffer
		if err := json.Indent(&out, raw, "", "  "); err != nil {
			// JSON with comments or trailing commas is common in config trees;
			// guessing at a repair would show something the file does not say.
			return formattedPreview{Reason: "不是严格 JSON，未格式化"}, false
		}
		return finishFormatted(out.String(), raw), true
	case ".go":
		out, err := format.Source(raw)
		if err != nil {
			return formattedPreview{Reason: "gofmt 无法解析这个文件"}, false
		}
		return finishFormatted(string(out), raw), true
	}
	return formattedPreview{Reason: "没有内置格式化器"}, false
}

func finishFormatted(text string, raw []byte) formattedPreview {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	result := formattedPreview{
		SourceLines: countTextLines(string(raw)),
		LineCount:   len(lines),
	}
	if len(lines) > previewFormatMaxLines {
		result.Content = strings.Join(lines[:previewFormatMaxLines], "\n")
		result.LineCount = previewFormatMaxLines
		result.Truncated = true
		return result
	}
	result.Content = text
	return result
}

func countTextLines(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}
