package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/heron-ai/heron-engine/builtin"
)

// runSkillCLI dispatches `heron skill [<name> [<script> [args...]]]`.
//
// A built-in Skill's text and scripts live in the binary, so reading one is a
// lookup and running one means writing a throwaway copy of that Skill's
// directory. Nothing is installed into the workspace: a Skill is not a file the
// project owns, and a copy there would be a second version of the same text.
func runSkillCLI(args []string) {
	names := builtin.SkillNames()

	if len(args) == 0 {
		for _, name := range names {
			fmt.Println(name)
		}
		return
	}

	name := strings.TrimSpace(args[0])
	if !slices.Contains(names, name) {
		fmt.Fprintf(os.Stderr, "unknown built-in skill %q\n", name)
		if len(names) > 0 {
			fmt.Fprintf(os.Stderr, "available: %s\n", strings.Join(names, ", "))
		}
		os.Exit(2)
	}

	// Listing the package is the discovery step: what a Skill ships is how a
	// caller finds out it can run `heron skill <name> <script>` at all.
	if len(args) == 1 || strings.HasPrefix(args[1], "-") {
		if err := listSkillFiles(name); err != nil {
			fmt.Fprintf(os.Stderr, "cannot list skill %s: %v\n", name, err)
			os.Exit(1)
		}
		return
	}

	os.Exit(runSkillScript(name, args[1], args[2:]))
}

func listSkillFiles(name string) error {
	skills, err := builtin.Skills()
	if err != nil {
		return err
	}
	return fs.WalkDir(skills, name, func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		fmt.Println(rel)
		return nil
	})
}

// runSkillScript extracts the Skill to a temporary directory and runs one of
// its scripts there. The whole package is written, not just the script: a
// script may reach a sibling file through a path derived from its own location.
func runSkillScript(name, script string, args []string) int {
	rel := path.Clean(path.Join(name, filepath.ToSlash(script)))
	if !strings.HasPrefix(rel, name+"/") {
		fmt.Fprintf(os.Stderr, "invalid script path %q\n", script)
		return 2
	}
	body, ok := builtin.SkillFile(rel)
	if !ok {
		fmt.Fprintf(os.Stderr, "skill %s has no file %q\n", name, script)
		return 2
	}

	tmpDir, err := os.MkdirTemp("", "heron-skill-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot create a temporary directory: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if err := extractSkill(name, tmpDir); err != nil {
		fmt.Fprintf(os.Stderr, "cannot extract skill %s: %v\n", name, err)
		return 1
	}

	scriptPath := filepath.Join(tmpDir, filepath.FromSlash(rel))
	if err := os.WriteFile(scriptPath, body, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "cannot write %s: %v\n", rel, err)
		return 1
	}

	argv := append(interpreterFor(body, scriptPath), scriptPath)
	cmd := exec.Command(argv[0], append(argv[1:], args...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	// The caller's working directory, not the temporary one: a script that
	// starts a service or reads a Flow config means the project it was invoked
	// from.
	if wd, wdErr := os.Getwd(); wdErr == nil {
		cmd.Dir = wd
	}
	if runErr := cmd.Run(); runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "cannot run %s: %v\n", rel, runErr)
		return 1
	}
	return 0
}

func extractSkill(name, destRoot string) error {
	skills, err := builtin.Skills()
	if err != nil {
		return err
	}
	return fs.WalkDir(skills, name, func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		target := filepath.Join(destRoot, filepath.FromSlash(rel))
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, readErr := fs.ReadFile(skills, rel)
		if readErr != nil {
			return readErr
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// interpreterFor reads the shebang. The shell dialects are not interchangeable
// here: a script written for bash may use arrays or [[ ]], which sh does not
// have, and the repository ships both kinds.
func interpreterFor(body []byte, scriptPath string) []string {
	if len(body) > 2 && body[0] == '#' && body[1] == '!' {
		line := string(body)
		if idx := strings.IndexByte(line, '\n'); idx > 0 {
			line = line[:idx]
		}
		fields := strings.Fields(strings.TrimPrefix(line, "#!"))
		if len(fields) > 0 {
			// "/usr/bin/env bash" means bash found on PATH, not that path.
			if filepath.Base(fields[0]) == "env" && len(fields) > 1 {
				return fields[1:]
			}
			return fields
		}
	}
	switch strings.ToLower(filepath.Ext(scriptPath)) {
	case ".sh", ".bash":
		return []string{"sh"}
	default:
		return []string{scriptPath}
	}
}
