package agent

import "testing"

func TestCommandsPhrase(t *testing.T) {
	cases := []struct {
		name    string
		command string
		phrase  string
		want    bool
	}{
		{"direct", "rm -rf /tmp/build", "rm -rf", true},
		{"after operator", "cd /tmp && rm -rf build", "rm -rf", true},
		{"after semicolon", "echo hi; rm -rf build", "rm -rf", true},
		{"newline separated", "echo hi\nrm -rf build", "rm -rf", true},
		{"xargs placement", "find . -name x | xargs rm -rf", "rm -rf", true},
		{"quoted command string", `bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"absolute interpreter", `/bin/sh -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"env with options", `env -i bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"env with assignment", `env FOO=1 bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"combined short option", `bash -lc "rm -rf /tmp/build"`, "rm -rf", true},
		{"sudo then shell", `sudo bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"assignment prefix", `ROOT=/tmp bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"nested shell string", `sh -c 'bash -c "rm -rf /tmp/build"'`, "rm -rf", true},
		{"doas with value option", `doas -u root bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"env unset then shell", `env -u HOME bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"timeout wrapper", `timeout 5 bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"nice wrapper", `nice -n 10 sh -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"su command string", `su root -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"runuser then shell", `runuser -u root -- sh -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"xargs then shell", `ls | xargs -0 sh -c 'rm -rf /tmp/build'`, "rm -rf", true},
		{"find exec then shell", `find . -exec sh -c 'rm -rf /tmp/build' {} \;`, "rm -rf", true},
		{"flock then shell", `flock /tmp/l bash -c "rm -rf /tmp/build"`, "rm -rf", true},
		{"script command string", `script -qc "rm -rf /tmp/build" /dev/null`, "rm -rf", true},
		{"watch command string", `watch -n1 "rm -rf /tmp/build"`, "rm -rf", true},
		{"eval string", `eval "rm -rf /tmp/build"`, "rm -rf", true},
		{"piped into shell", `printf 'rm -rf /tmp/build' | sh`, "rm -rf", true},
		{"piped into env-wrapped shell", `printf 'rm -rf /tmp/build' | env -u HOME sh`, "rm -rf", true},
		{"piped into doas-wrapped shell", `printf 'rm -rf /tmp/build' | doas -u root sh`, "rm -rf", true},
		{"piped into timeout-wrapped shell", `printf 'rm -rf /tmp/build' | timeout --signal TERM 5 sh`, "rm -rf", true},
		{"piped into sudo-wrapped shell", `printf 'rm -rf /tmp/build' | sudo -u root sh`, "rm -rf", true},
		{"herestring script", `bash <<< "rm -rf /tmp/build"`, "rm -rf", true},
		{"line continuation", "rm \\\n-rf /tmp/build", "rm -rf", true},
		{"backtick command substitution", "X=`sh -c 'rm -rf /tmp/build'`", "rm -rf", true},
		{"ansi-c quoted script", `bash -c $'rm -rf /tmp/build'`, "rm -rf", true},
		{"variable program string", `sh -c "$CMD"`, "rm -rf", true},
		{"substitution in assignment", `x="$(rm -rf /tmp/build)"`, "rm -rf", true},
		{"substitution in echo", `echo "$(rm -rf /tmp/build)"`, "rm -rf", true},
		{"backtick in double quotes", "echo \"`rm -rf /tmp/build`\"", "rm -rf", true},
		{"env split string", `env -S 'bash -c "rm -rf /tmp/build"'`, "rm -rf", true},
		{"env split string inline", `env --split-string='bash -c "rm -rf /tmp/build"'`, "rm -rf", true},
		{"sudo prefix", "sudo shutdown -h now", "sudo ", true},

		{"grep for the phrase", `grep "rm -rf" src/main.go`, "rm -rf", false},
		{"grep pipe", `strings ./bin | grep -i -m 20 "rm -rf"`, "rm -rf", false},
		{"echo quoted", `echo "rm -rf"`, "rm -rf", false},
		{"heredoc body", "python3 - <<'PY'\ncand = ['rm -rf', 'mkfs']\nprint(cand)\nPY", "rm -rf", false},
		{"heredoc with quoted delimiter", "cat <<\"EOF\"\nrm -rf is a phrase\nEOF", "rm -rf", false},
		{"comment", "echo hi  # rm -rf later", "rm -rf", false},
		{"different phrase", "rm -f build", "rm -rf", false},
		{"phrase inside one word", "echo rm-rf", "rm -rf", false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := commandsPhrase(testCase.command, testCase.phrase); got != testCase.want {
				t.Fatalf("commandsPhrase(%q, %q) = %v, want %v", testCase.command, testCase.phrase, got, testCase.want)
			}
		})
	}
}

func TestCommandsPhraseUnterminatedQuoteFallsBackToTextMatch(t *testing.T) {
	// An unterminated quote cannot be split; the gate must stay conservative and
	// keep asking rather than let the text through.
	if !commandsPhrase(`grep "rm -rf`, "rm -rf") {
		t.Fatal("unterminated quote should fall back to whole-text matching")
	}
}
