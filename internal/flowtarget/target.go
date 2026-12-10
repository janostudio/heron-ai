// Package flowtarget splits the optional "@team" prefix off a user message.
//
// It deliberately knows nothing about configuration: whether the name refers to
// a Team bound in the current Flow is a question only the runtime can answer,
// because only the runtime holds the Flow. Keeping the prefix grammar here
// means the terminal, the HTTP handler and the JSON-RPC server cannot disagree
// about what counts as a target.
package flowtarget

import "strings"

// Cut reports whether text begins with an "@name" target and returns the name
// together with the text that follows it.
//
// The grammar is "leading @, one or more name characters, then end or space".
// A bare "@" or "@ name" is not a target: both are ordinary text someone may
// have typed. Only the first token counts, so an address or a decorator in the
// body of the message is left alone.
func Cut(text string) (name, rest string, ok bool) {
	trimmed := strings.TrimLeft(text, " \t")
	if !strings.HasPrefix(trimmed, "@") {
		return "", "", false
	}
	body := trimmed[1:]
	end := strings.IndexFunc(body, func(r rune) bool { return !isNameRune(r) })
	if end < 0 {
		end = len(body)
	}
	if end == 0 {
		return "", "", false
	}
	if end < len(body) && !isSeparator(rune(body[end])) {
		// "@meta)" or "@meta," — the name runs into punctuation, so this is
		// prose rather than a target.
		return "", "", false
	}
	return body[:end], strings.TrimLeft(body[end:], " \t"), true
}

// Strip returns text without its target prefix. Text with no prefix — and text
// whose prefix was already removed — comes back unchanged, which makes it safe
// to apply again on a stored message.
func Strip(text string) string {
	if _, rest, ok := Cut(text); ok {
		return rest
	}
	return text
}

func isNameRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	case r == '_' || r == '-' || r == '.':
		return true
	}
	return false
}

func isSeparator(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r'
}
