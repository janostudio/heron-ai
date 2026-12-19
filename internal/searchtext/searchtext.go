// Package searchtext provides the shared tokenizer used by derived SQLite
// indexes: ASCII alphanumeric runs stay whole words and Han runs become
// overlapping bigrams so substring queries work without a dictionary.
package searchtext

import (
	"strings"
	"unicode"
)

// Tokens splits text into lowercase, deduplicated search tokens.
func Tokens(text string) []string {
	text = strings.ToLower(text)
	seen := map[string]bool{}
	var tokens []string
	add := func(token string) {
		if token == "" || seen[token] {
			return
		}
		seen[token] = true
		tokens = append(tokens, token)
	}
	var word []rune
	var han []rune
	flushWord := func() {
		if len(word) > 0 {
			add(string(word))
			word = nil
		}
	}
	flushHan := func() {
		if len(han) == 0 {
			return
		}
		if len(han) == 1 {
			add(string(han))
		} else {
			for i := 0; i+1 < len(han); i++ {
				add(string(han[i : i+2]))
			}
		}
		han = nil
	}
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			han = append(han, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushHan()
			word = append(word, r)
		case r == '_' || r == '-':
			flushHan()
			flushWord()
		default:
			flushWord()
			flushHan()
		}
	}
	flushWord()
	flushHan()
	return tokens
}
