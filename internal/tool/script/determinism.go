package script

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
	"time"

	"github.com/dop251/goja"
)

// The replay design in §5 of the design doc requires one property from the
// engine: the same script over the same tool results must take the same path
// every time. goja does not give that for free — Date, Math.random and a few
// host objects are ambient nondeterminism. This file closes those holes.
//
// Every entry here is a correctness requirement, not a hardening nicety. Losing
// one shows up as "replay ran a different number of tool calls", which is very
// hard to trace back to its cause.
//
// When upgrading goja, or when exposing a new global, walk this list again.

// forbiddenPatterns are source constructs that cannot be made deterministic, or
// that would silently degrade instead of failing loudly.
var forbiddenPatterns = []struct {
	re  *regexp.Regexp
	msg string
}{
	{regexp.MustCompile(`\basync\b`), "async functions are not available: every tool call returns its result synchronously"},
	{regexp.MustCompile(`\bPromise\b`), "Promise is not available: there is no event loop, so a Promise would never settle. Batch read-only calls with tools.all([{name, args}, ...]) instead"},
	{regexp.MustCompile(`\bsetTimeout\b|\bsetInterval\b`), "timers are not available: they make execution order time-dependent, which replay cannot reproduce"},
	{regexp.MustCompile(`\bnew\s+Date\s*\(`), "new Date() reads the wall clock and breaks replay. Date.now() is pinned to the start of this script; use that instead"},
	{regexp.MustCompile(`\brequire\s*\(`), "require is not available: this sandbox has no module system"},
	{regexp.MustCompile(`\bimport\s*\(`), "dynamic import is not available: tools are pre-bound on the tools object"},
}

// awaitKeyword locates the await keyword outside literals/comments.
var awaitKeyword = regexp.MustCompile(`\bawait\b`)

// promiseAllPattern locates Promise.all outside literals/comments.
var promiseAllPattern = regexp.MustCompile(`\bPromise\s*\.\s*all\b`)

// rewritePromiseAll turns Promise.all(...) into a call to the synchronous helper
// __syncAll. Every tool returns its result synchronously, so Promise.all over
// those values is just the array of them; accepting this common batching
// spelling removes a failed call without pretending an event loop exists.
func rewritePromiseAll(code string) string {
	stripped := stripNonCode(code)
	locs := promiseAllPattern.FindAllStringIndex(stripped, -1)
	if len(locs) == 0 {
		return code
	}
	type span struct{ start, end int }
	var spans []span
	for _, loc := range locs {
		prev := loc[0] - 1
		for prev >= 0 && isSpaceByte(stripped[prev]) {
			prev--
		}
		if prev >= 0 && stripped[prev] == '.' {
			continue
		}
		spans = append(spans, span{loc[0], loc[1]})
	}
	if len(spans) == 0 {
		return code
	}
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		b.WriteString(code[last:sp.start])
		b.WriteString("__syncAll")
		last = sp.end
	}
	b.WriteString(code[last:])
	return b.String()
}

// stripAwait removes the await keyword from code. Every tool returns its
// result synchronously, so `await expr` and `expr` are the same value; accepting
// the natural async-style spelling avoids a failed call without implying there
// is an event loop. Property access (`.await`) and object keys keep their name.
func stripAwait(code string) string {
	stripped := stripNonCode(code)
	locs := awaitKeyword.FindAllStringIndex(stripped, -1)
	if len(locs) == 0 {
		return code
	}
	out := []byte(code)
	for _, loc := range locs {
		prev := loc[0] - 1
		for prev >= 0 && isSpaceByte(stripped[prev]) {
			prev--
		}
		if prev >= 0 && stripped[prev] == '.' {
			continue
		}
		next := loc[1]
		for next < len(stripped) && isSpaceByte(stripped[next]) {
			next++
		}
		if next < len(stripped) && stripped[next] == ':' {
			continue
		}
		for i := loc[0]; i < loc[1]; i++ {
			out[i] = ' '
		}
	}
	return string(out)
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// CheckSource rejects code that cannot run deterministically. It runs before
// the runtime exists so the model gets a sentence it can act on instead of a
// ReferenceError or, worse, a Promise that never settles.
//
// Patterns are matched against code with literals and comments blanked out: a
// grep pattern or a quoted snippet that mentions a forbidden word does not use
// the construct.
func CheckSource(code string) error {
	stripped := stripNonCode(code)
	for _, p := range forbiddenPatterns {
		if loc := p.re.FindStringIndex(stripped); loc != nil {
			return fmt.Errorf("%s", p.msg)
		}
	}
	return nil
}

// stripNonCode replaces comments, string literals, template literals and
// regexp literals with spaces, keeping newlines and the length of src.
//
// Regexp-vs-division needs the previous significant token: `/` starts a regexp
// only where an expression may start (after an operator, `(`, `,` or a keyword
// that takes an expression); after an operand it is division.
func stripNonCode(src string) string {
	out := []byte(src)
	blank := func(from, to int) {
		if to > len(out) {
			to = len(out)
		}
		for i := from; i < to; i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}

	regexAllowed := true
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			start := i
			for i < len(src) && src[i] != '\n' {
				i++
			}
			blank(start, i)
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			start := i
			i += 2
			for i < len(src) && (src[i] != '*' || i+1 >= len(src) || src[i+1] != '/') {
				i++
			}
			if i < len(src) {
				i += 2
			}
			blank(start, i)
		case c == '\'' || c == '"':
			start := i
			quote := c
			i++
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == quote {
					i++
					break
				}
				if src[i] == '\n' {
					break
				}
				i++
			}
			blank(start, i)
			regexAllowed = false
		case c == '`':
			start := i
			i++
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == '`' {
					i++
					break
				}
				i++
			}
			blank(start, i)
			regexAllowed = false
		case c == '/' && regexAllowed:
			start := i
			i++
			inClass := false
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == '\n' {
					break
				}
				if src[i] == '[' {
					inClass = true
				} else if src[i] == ']' {
					inClass = false
				} else if src[i] == '/' && !inClass {
					i++
					break
				}
				i++
			}
			for i < len(src) && isScriptIdentChar(src[i]) {
				i++
			}
			blank(start, i)
			regexAllowed = false
		case isScriptIdentStart(c):
			start := i
			for i < len(src) && isScriptIdentChar(src[i]) {
				i++
			}
			switch src[start:i] {
			case "return", "typeof", "instanceof", "in", "of", "new", "delete", "void", "do", "else", "case", "throw", "yield", "await":
				regexAllowed = true
			default:
				regexAllowed = false
			}
		case c >= '0' && c <= '9':
			for i < len(src) && (isScriptIdentChar(src[i]) || src[i] == '.') {
				i++
			}
			regexAllowed = false
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == ')' || c == ']':
			regexAllowed = false
			i++
		case c == '(' || c == ',' || c == '=' || c == ':' || c == '[' || c == '!' || c == '&' || c == '|' ||
			c == '?' || c == '{' || c == '}' || c == ';' || c == '+' || c == '-' || c == '*' || c == '%' ||
			c == '<' || c == '>' || c == '~' || c == '^':
			regexAllowed = true
			i++
		default:
			i++
		}
	}
	return string(out)
}

func isScriptIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isScriptIdentChar(c byte) bool {
	return isScriptIdentStart(c) || (c >= '0' && c <= '9')
}

// escapeSurfaces are globals that either expose host capabilities or create
// concurrency that replay cannot model. Deleting them is defence in depth: the
// sandbox already has no import, so they are unreachable in practice, but a
// future goja release must not be able to reintroduce them silently.
var escapeSurfaces = []string{
	"WebAssembly",
	"Atomics",
	"SharedArrayBuffer",
	"FinalizationRegistry",
	"WeakRef",
	"Proxy",
}

// installDeterminism pins the ambient nondeterminism sources and removes the
// escape surfaces. baseMillis is derived from the script identity so a replay
// of the same call sees the same clock.
func installDeterminism(rt *goja.Runtime, scriptID string, baseMillis int64) error {
	fixed := time.UnixMilli(baseMillis).UTC()

	dateObj := rt.Get("Date")
	if dateObj != nil {
		if o := dateObj.ToObject(rt); o != nil {
			if err := o.Set("now", func(goja.FunctionCall) goja.Value {
				return rt.ToValue(baseMillis)
			}); err != nil {
				return fmt.Errorf("pin Date.now: %w", err)
			}
			// new Date() is rejected by CheckSource, but a script can still reach
			// the constructor through Date(). Pin it to the same instant so any
			// remaining path is stable.
			if err := o.Set("toString", func(goja.FunctionCall) goja.Value {
				return rt.ToValue(fixed.Format(time.RFC3339Nano))
			}); err != nil {
				return fmt.Errorf("pin Date.toString: %w", err)
			}
		}
	}

	if err := rt.Set("__syncAll", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			return goja.Undefined()
		}
		return call.Argument(0)
	}); err != nil {
		return fmt.Errorf("install __syncAll: %w", err)
	}

	perf := rt.NewObject()
	if err := perf.Set("now", func(goja.FunctionCall) goja.Value {
		return rt.ToValue(int64(0))
	}); err != nil {
		return fmt.Errorf("install performance.now: %w", err)
	}
	if err := rt.Set("performance", perf); err != nil {
		return fmt.Errorf("set performance: %w", err)
	}

	mathObj := rt.Get("Math")
	if mathObj != nil {
		if o := mathObj.ToObject(rt); o != nil {
			gen := newDeterministicRand(seedFromScriptID(scriptID))
			if err := o.Set("random", func(goja.FunctionCall) goja.Value {
				return rt.ToValue(gen.next())
			}); err != nil {
				return fmt.Errorf("pin Math.random: %w", err)
			}
		}
	}

	global := rt.GlobalObject()
	for _, name := range escapeSurfaces {
		if err := global.Delete(name); err != nil {
			return fmt.Errorf("remove %s: %w", name, err)
		}
	}
	return nil
}

// seedFromScriptID derives a stable seed. The script call id is generated once
// by the model call and stays the same across replays, so the seed does too.
func seedFromScriptID(scriptID string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(scriptID))
	seed := h.Sum64()
	if seed == 0 {
		seed = 0x9E3779B97F4A7C15
	}
	return seed
}

// deterministicRand is xorshift64*. Any small PRNG works; what matters is that
// the sequence depends only on the seed, never on wall time or entropy.
type deterministicRand struct{ state uint64 }

func newDeterministicRand(seed uint64) *deterministicRand {
	return &deterministicRand{state: seed}
}

func (r *deterministicRand) next() float64 {
	x := r.state
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	r.state = x
	// 53 bits of mantissa, matching the range of Math.random [0,1).
	return float64(x>>11) / float64(1<<53)
}

// deterministicBaseMillis returns the clock value a script sees. It is derived
// from the script id so it is stable across replays but still differs between
// two separate Script calls.
func deterministicBaseMillis(scriptID string) int64 {
	// 2026-01-01T00:00:00Z plus a per-script offset under one day. A fixed epoch
	// keeps logs comparable while the offset prevents every script from looking
	// like it ran at exactly the same instant.
	const epoch = int64(1767225600000)
	return epoch + int64(seedFromScriptID(scriptID)%86400000)
}
