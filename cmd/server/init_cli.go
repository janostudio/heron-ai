package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/heron-ai/heron-engine/builtin"
	"github.com/heron-ai/heron-engine/internal/skillsync"
)

// heron init: make a directory into a workspace the engine can run in.
//
// What a new tree actually needs is three definitions and the skills that
// explain them. The definitions are short enough to write here; the skills are
// the ones the engine ships, so they arrive by the same path `--serve` uses —
// a fresh workspace starts in step with the binary instead of with whatever the
// last copy left behind.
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
			fmt.Fprintln(stdout, "usage: heron init [--force] [dir]")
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
	files := map[string]string{
		filepath.Join(".agents", "flows", "default.yml"):       flowScaffold,
		filepath.Join(".agents", "teams", "solo.yml"):          teamScaffold,
		filepath.Join(".agents", "agents", "solo", "AGENT.md"): agentScaffold,
	}

	written, kept := []string{}, []string{}
	for rel, content := range files {
		path := filepath.Join(root, rel)
		if _, statErr := os.Stat(path); statErr == nil && !force {
			kept = append(kept, rel)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return err
		}
		written = append(written, rel)
	}

	source, err := builtin.Skills()
	if err != nil {
		return err
	}
	synced, err := skillsync.SyncWith(root, source, version, force)
	if err != nil {
		return err
	}

	for _, rel := range written {
		fmt.Fprintf(stdout, "created  %s\n", rel)
	}
	for _, rel := range kept {
		fmt.Fprintf(stdout, "kept     %s（已存在，--force 覆盖）\n", rel)
	}
	fmt.Fprintf(stdout, "skills   %s\n", synced.Summary())
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "下一步：")
	fmt.Fprintln(stdout, "  1. 在 .agents/models.json 里写模型与凭据（或用 heron 的模型目录）")
	fmt.Fprintln(stdout, "  2. heron --check-config            验证定义")
	fmt.Fprintln(stdout, "  3. heron --serve --port 8080       起服务")
	return nil
}

const flowScaffold = `id: default
entry: solo

# 一个入口 team、一个 call、一个 agent：先能跑起来，再按需要加分支。
teams:
  solo:
    team: solo
    lifecycle: shared
    inputs:
      user_message: true
`

const teamScaffold = `id: solo
goal: 用一个 Agent 完成用户交给的任务。

state:
  enabled: true
  max_items: 20
  max_chars: 4000

calls:
  respond:
    type: agent
    agent: solo
    responsibility: 理解用户诉求并给出完整答复。
    inputs:
      user_message: true

output:
  from: respond
  record: SoloReply
  scope: flow
`

const agentScaffold = `---
name: solo
persona:
  role: "通用助手"
  goal: "完成分配给你的任务，并给出清晰、可验证的结果"
  backstory: "一个通用型 AI Agent"
model:
  model: ""
tools:
  builtin:
    - Read
    - Grep
    - Glob
    - Bash
loop:
  max_rounds: 14
---

你是这个工作区的助手。回答直接落在结论上，需要证据时给出能核对的位置。
`
