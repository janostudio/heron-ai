package agent

import (
	"path"
	"strings"
)

// maxPhraseDepth bounds how many nested shell strings are unwrapped. A program
// string can only get shorter at each level, so the limit is a guard against
// pathological input rather than a real depth; when it is reached the answer is
// "ask", which is the safe direction for a gate.
const maxPhraseDepth = 8

// shellSegments splits a command into the words of each simple command it runs.
//
// Quote content stays in one word, operators end a segment, comments are
// dropped and a heredoc body is skipped because it is data rather than
// commands. Phrase matching needs this split to tell "runs the phrase" from
// "mentions the phrase": matching the raw text refuses `grep "rm -rf"` while a
// word split still finds the phrase wherever a shell would execute it.
//
// ok is false when the text cannot be split confidently (an unterminated
// quote). Callers must then fall back to whole-text matching: a gate that
// guesses is worse than one that asks too often.
func shellSegments(command string) ([][]string, bool) {
	return shellSegmentsDepth(command, 0)
}

func shellSegmentsDepth(command string, depth int) ([][]string, bool) {
	var segments [][]string
	var words []string
	var word strings.Builder
	inWord := false
	var pendingHeredocs []string
	heredocEnd := ""

	flushWord := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	flushSegment := func() {
		flushWord()
		if len(words) > 0 {
			segments = append(segments, words)
			words = nil
		}
	}

	i, n := 0, len(command)
	for i < n {
		if heredocEnd != "" {
			end := strings.IndexByte(command[i:], '\n')
			if end < 0 {
				return segments, true
			}
			if strings.TrimSpace(command[i:i+end]) == heredocEnd {
				heredocEnd = ""
			}
			i += end + 1
			continue
		}
		c := command[i]
		switch {
		case c == '\n':
			flushSegment()
			i++
			if len(pendingHeredocs) > 0 {
				heredocEnd, pendingHeredocs = pendingHeredocs[0], pendingHeredocs[1:]
			}
		case c == '#' && !inWord:
			for i < n && command[i] != '\n' {
				i++
			}
		case c == '\'' || c == '"' || (c == '$' && i+1 < n && (command[i+1] == '\'' || command[i+1] == '"')):
			if c == '$' {
				i++
			}
			quote := command[i]
			i++
			var content strings.Builder
			for i < n && command[i] != quote {
				word.WriteByte(command[i])
				content.WriteByte(command[i])
				i++
			}
			if i >= n {
				return nil, false
			}
			i++
			inWord = true
			// A single-quoted string is data. A double-quoted one still runs
			// command substitution, so `x="$(rm -rf /tmp/x)"` deletes even
			// though the phrase sits inside quotes. Splitting the substitution
			// as its own segments is what keeps that from being read as text.
			if quote == '"' && depth < maxPhraseDepth && runsSubstitution(content.String()) {
				if inner, innerOK := shellSegmentsDepth(content.String(), depth+1); innerOK {
					segments = append(segments, inner...)
				}
			}
		case c == '\\' && i+1 < n:
			// A backslash-newline is a line continuation: it joins the words on
			// both sides (`rm \` + newline + `-rf` is one command).
			if command[i+1] == '\n' {
				i += 2
				continue
			}
			word.WriteByte(command[i+1])
			i += 2
			inWord = true
		case c == ';' || c == '&' || c == '|' || c == '(' || c == ')' || c == '{' || c == '}' || c == '`':
			flushSegment()
			operator := c
			i++
			for i < n && command[i] == operator && (operator == '&' || operator == '|') {
				i++
			}
		case c == '<' && i+2 < n && command[i+1] == '<' && command[i+2] == '<':
			// A herestring feeds the next word to a program as its input, which
			// for a shell means "run this". Ending the segment there puts the
			// word in command position, where the phrase is looked for.
			flushSegment()
			i += 3
		case c == '<' && i+1 < n && command[i+1] == '<':
			flushWord()
			i += 2
			if i < n && command[i] == '-' {
				i++
			}
			for i < n && (command[i] == ' ' || command[i] == '\t') {
				i++
			}
			var delimiter strings.Builder
			for i < n && !isShellBreak(command[i]) {
				if command[i] == '\'' || command[i] == '"' {
					quote := command[i]
					i++
					for i < n && command[i] != quote {
						delimiter.WriteByte(command[i])
						i++
					}
					if i >= n {
						return nil, false
					}
					i++
					continue
				}
				delimiter.WriteByte(command[i])
				i++
			}
			if delimiter.Len() > 0 {
				pendingHeredocs = append(pendingHeredocs, delimiter.String())
			}
		case c == ' ' || c == '\t' || c == '\r':
			flushWord()
			i++
		default:
			word.WriteByte(c)
			i++
			inWord = true
		}
	}
	flushSegment()
	return segments, true
}

// runsSubstitution reports whether a double-quoted string contains command
// substitution, which a shell executes even though the rest of the string is
// data.
func runsSubstitution(content string) bool {
	return strings.Contains(content, "$(") || strings.Contains(content, "`")
}

func isShellBreak(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', ';', '&', '|', '<', '>', '(', ')', '{', '}', '`':
		return true
	}
	return false
}

// commandsPhrase reports whether a shell command runs a guarded phrase.
//
// A phrase hits when its words appear consecutively in any simple command, so
// `rm -rf x`, `cd y && rm -rf x` and `xargs rm -rf` all hit. Content inside
// quotes or a heredoc is one word and therefore never splits into a phrase:
// `grep "rm -rf"` reads the phrase instead of running it.
//
// It covers what the command text spells out: a program string handed to a
// shell, an interpreter or a program-string holder, at any position of a
// segment, including through double-quoted command substitution and line
// continuations. It cannot cover, and does not claim to: a program name
// assembled from variables (`$SHELL -c ...`) or aliases, a script decoded by
// another program (`... | base64 -d | sh`), another language's `-c`/`-e`
// (`python3 -c ...`), a script file (`bash script.sh`), remote execution
// (`ssh host '...'`), and a shell fed from standard input behind a wrapper whose
// first positional argument is not its program (`printf ... | flock /tmp/l sh`,
// `printf ... | su root`, `printf ... | runuser -u x -- sh`). The phrase list
// itself is unchanged: `rm -r -f` does not match `rm -rf`.
func commandsPhrase(command, phrase string) bool {
	return commandsPhraseDepth(command, strings.Fields(strings.ToLower(phrase)), 0)
}

func commandsPhraseDepth(command string, phraseWords []string, depth int) bool {
	if len(phraseWords) == 0 {
		return false
	}
	if depth > maxPhraseDepth {
		return true
	}
	lowered := strings.ToLower(command)
	text := strings.Join(phraseWords, " ")
	segments, ok := shellSegments(lowered)
	if !ok {
		return strings.Contains(lowered, text)
	}
	if segmentsContainSequence(segments, phraseWords) {
		return true
	}
	for _, segment := range segments {
		if segmentRunsPhrase(segment, phraseWords, depth) {
			return true
		}
	}
	// A shell with no program argument reads its script from standard input
	// (`printf 'rm -rf x' | sh`). The text is still in the command, so its
	// presence anywhere is enough to ask.
	if pipelineFeedsShellScript(segments) && strings.Contains(lowered, text) {
		return true
	}
	return false
}

// segmentRunsPhrase looks for a program string at every position of a segment,
// not only at its head: `xargs sh -c`, `find -exec sh -c`, `timeout 5 bash -c`
// and `nice -n 10 sh -c` all hand one to a shell from the argument list.
func segmentRunsPhrase(segment []string, phraseWords []string, depth int) bool {
	for index, word := range segment {
		name := baseCommand(word)
		rest := segment[index+1:]
		switch {
		case isShellInterpreter(name):
			if inner, ok := programStringFrom(rest); ok && commandStringRunsPhrase(inner, phraseWords, depth) {
				return true
			}
		case name == "eval":
			if commandStringRunsPhrase(strings.Join(rest, " "), phraseWords, depth) {
				return true
			}
		case name == "watch":
			// `watch [-n1] "<command>"`: the first non-flag word is the command.
			for _, arg := range rest {
				if strings.HasPrefix(arg, "-") {
					continue
				}
				if commandStringRunsPhrase(arg, phraseWords, depth) {
					return true
				}
				break
			}
		case name == "env":
			// `env -S 'bash -c "…"'` re-splits its value into a command line, so
			// the program string is one token that nothing else would unpack.
			for offset, arg := range rest {
				switch {
				// The command is lowercased before it is split, so `-S` arrives
				// as `-s`.
				case arg == "-s" || arg == "--split-string":
					if offset+1 < len(rest) && commandStringRunsPhrase(rest[offset+1], phraseWords, depth) {
						return true
					}
				case strings.HasPrefix(arg, "--split-string="):
					if commandStringRunsPhrase(strings.TrimPrefix(arg, "--split-string="), phraseWords, depth) {
						return true
					}
				}
			}
		case isProgramStringHolder(name):
			if inner, ok := programStringFrom(rest); ok && commandStringRunsPhrase(inner, phraseWords, depth) {
				return true
			}
		}
	}
	return false
}

// isProgramStringHolder names the programs that take another program as a -c
// argument without being a shell themselves.
func isProgramStringHolder(name string) bool {
	switch name {
	case "su", "runuser", "script", "systemd-run":
		return true
	}
	return false
}

// programStringFrom returns the program text given with -c/--command, when the
// argument list carries one.
func programStringFrom(args []string) (string, bool) {
	for index := 0; index < len(args); index++ {
		switch {
		case args[index] == "--":
			return "", false
		case isProgramStringFlag(args[index]):
			if index+1 < len(args) {
				return args[index+1], true
			}
			return "", false
		}
	}
	return "", false
}

// isProgramStringFlag reports whether an argument asks for a program string.
// The comparison happens on the already-lowercased command, which is why `-s`
// stands for `env -S` here and why a capital `-C` needs no separate case.
func isProgramStringFlag(arg string) bool {
	if arg == "-c" || arg == "--command" {
		return true
	}
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") {
		return false
	}
	// A combined short option such as -lc or -qc still means "run this string".
	return strings.Contains(arg[1:], "c")
}

// commandStringRunsPhrase decides whether a program string runs the phrase. A
// string whose program name is itself unknown (`sh -c "$CMD"`) cannot be read
// statically, and asking is the only safe answer for it.
func commandStringRunsPhrase(inner string, phraseWords []string, depth int) bool {
	trimmed := strings.TrimSpace(inner)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "$") || strings.HasPrefix(trimmed, "`") {
		return true
	}
	return commandsPhraseDepth(trimmed, phraseWords, depth+1)
}

// pipelineFeedsShellScript reports whether some segment starts a shell that has
// no program of its own and therefore reads its script from standard input.
func pipelineFeedsShellScript(segments [][]string) bool {
	for _, segment := range segments {
		name, args := resolveCommand(segment)
		if name == "" || !isShellInterpreter(name) {
			continue
		}
		hasProgram := false
		for _, arg := range args {
			if strings.HasPrefix(arg, "-") {
				if isProgramStringFlag(arg) {
					hasProgram = true
					break
				}
				continue
			}
			hasProgram = true
			break
		}
		if !hasProgram {
			return true
		}
	}
	return false
}

// resolveCommand returns the command a segment actually runs: assignments and
// pass-through wrappers (`sudo`, `env`, `nohup`) are skipped together with
// their options and values, because the phrase is executed by what comes after
// them.
// wrapperOptionValues lists the options of a pass-through wrapper that consume
// the next word. Skipping only the flag would leave its value in command
// position (`env -u HOME sh` would read as "HOME"), and the wrapper would be
// mistaken for the program.
var wrapperOptionValues = map[string]map[string]struct{}{
	"env": {
		"-u": {}, "--unset": {}, "-c": {}, "--chdir": {}, "-s": {}, "--split-string": {},
	},
	"sudo": {
		"-u": {}, "--user": {}, "-g": {}, "--group": {}, "-p": {}, "--prompt": {},
		"-c": {}, "--close-from": {}, "-h": {}, "--host": {}, "-r": {}, "--role": {},
		"-t": {}, "--type": {},
	},
	"doas":    {"-u": {}, "-c": {}},
	"nice":    {"-n": {}, "--adjustment": {}},
	"timeout": {"-s": {}, "--signal": {}, "-k": {}, "--kill-after": {}},
	"stdbuf":  {"-i": {}, "-o": {}, "-e": {}},
	"nohup":   {},
	"command": {},
	"exec":    {"-a": {}},
	"time":    {"-f": {}, "--format": {}, "-o": {}, "--output": {}},
	"flock":   {"-w": {}, "--timeout": {}, "-E": {}, "--conflict-exit-code": {}},
}

func resolveCommand(segment []string) (string, []string) {
	index := 0
	for index < len(segment) {
		word := segment[index]
		if isAssignmentWord(word) {
			index++
			continue
		}
		values, wrapper := wrapperOptionValues[baseCommand(word)]
		if !wrapper {
			return baseCommand(word), segment[index+1:]
		}
		index++
		for index < len(segment) {
			next := segment[index]
			if isAssignmentWord(next) {
				index++
				continue
			}
			if !strings.HasPrefix(next, "-") {
				// `timeout 5 cmd`: the duration is not the program.
				if isNumericWord(next) {
					index++
					continue
				}
				break
			}
			if _, takesValue := values[next]; takesValue {
				index += 2
				continue
			}
			index++
		}
	}
	return "", nil
}

func isNumericWord(word string) bool {
	if word == "" {
		return false
	}
	for _, char := range word {
		if (char < '0' || char > '9') && char != '.' {
			return false
		}
	}
	return true
}

func baseCommand(word string) string {
	name := path.Base(strings.TrimSpace(word))
	return strings.TrimSuffix(name, ".exe")
}

func isAssignmentWord(word string) bool {
	equals := strings.IndexByte(word, '=')
	if equals <= 0 {
		return false
	}
	for index, char := range word[:equals] {
		switch {
		case char == '_' || (char >= 'A' && char <= 'Z') || (char >= 'a' && char <= 'z'):
		case index > 0 && char >= '0' && char <= '9':
		default:
			return false
		}
	}
	return true
}

func isShellInterpreter(name string) bool {
	switch baseCommand(name) {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "busybox":
		return true
	}
	return false
}

func segmentsContainSequence(segments [][]string, phrase []string) bool {
	for _, segment := range segments {
		if len(segment) < len(phrase) {
			continue
		}
		for start := 0; start+len(phrase) <= len(segment); start++ {
			matched := true
			for offset, want := range phrase {
				if segment[start+offset] != want {
					matched = false
					break
				}
			}
			if matched {
				return true
			}
		}
	}
	return false
}
