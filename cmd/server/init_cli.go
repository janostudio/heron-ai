package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// heron init: make a directory into a workspace the engine can run in.
//
// What a new tree needs is three definitions and nothing else: the built-in
// skills are read from the binary, so a fresh workspace does not start with a
// copy of them to keep in step.
func runInitCLI(args []string) {
	if err := runInit(args, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func runInit(args []string, stdout io.Writer) error {
	dir := "."
	force := false
	for _, arg := range args {
		switch arg {
		case "--force", "-f":
			force = true
		case "-h", "--help":
			_, _ = fmt.Fprintln(stdout, "usage: heron init [--force] [dir]")
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("unknown flag %q", arg)
			}
			dir = arg
		}
	}

	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}

	written, kept := []string{}, []string{}
	for _, file := range workspacePreset {
		path := filepath.Join(root, file.path)
		if _, statErr := os.Stat(path); statErr == nil && !force {
			kept = append(kept, file.path)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(file.content), 0o644); err != nil {
			return err
		}
		written = append(written, file.path)
	}

	report := func(format string, args ...any) {
		_, _ = fmt.Fprintf(stdout, format, args...)
	}
	for _, rel := range written {
		report("created  %s\n", rel)
	}
	for _, rel := range kept {
		report("kept     %s（已存在，--force 覆盖）\n", rel)
	}
	report("\n下一步：\n")
	report("  1. 在 .agents/models.json 里写模型与凭据（或用 heron 的模型目录）\n")
	report("  2. heron --check-config            验证定义\n")
	report("  3. heron --serve --port 8080       起服务\n")
	report("\n入口是 help。要加角色或改编排，起服务后把消息发给 @meta。\n")
	return nil
}
