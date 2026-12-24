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
//
// The one thing init leaves unwritten is models.json: the base URL and the key
// belong to the user's environment, so init prints the smallest usable one
// instead.
const modelsJSONExample = `{
  "model": "deepseek-v4.1-flash",
  "models": [
    {
      "id": "deepseek-v4.1-flash",
      "name": "deepseek-v4.1-flash",
      "protocol": "openai_chat",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "${DEEPSEEK_API_KEY}"
    }
  ]
}`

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

	report := func(format string, args ...any) {
		_, _ = fmt.Fprintf(stdout, format, args...)
	}

	report("init 会在 %s 建出一个工作区，写入这些文件（已存在的保留，--force 覆盖）：\n", root)
	for _, file := range workspacePreset {
		report("  %s\n", file.path)
	}
	report("之后只剩一件事：在 .agents/models.json 里配一个模型。这个文件不由 init 写——地址和 key 属于你的环境。最小可用内容：\n\n%s\n\n", modelsJSONExample)
	report("api_key 也可以整段省略：按 protocol 读环境变量 OPENAI_API_KEY（openai_chat）或 ANTHROPIC_API_KEY（anthropic_messages）。\n")
	report("然后在工作区根目录启动 HTTP 服务与内置 Web UI：\n\n")
	report("  heron --serve\n\n")
	report("默认读 .agents/flows/default.yml、监听 127.0.0.1:8080，打开 http://127.0.0.1:8080 即可，不用传 --flow / --port。\n")
	report("绑非回环地址（--host 0.0.0.0）必须带 --auth-token 或 HERON_SERVE_TOKEN。\n\n")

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

	for _, rel := range written {
		report("created  %s\n", rel)
	}
	for _, rel := range kept {
		report("kept     %s（已存在，--force 覆盖）\n", rel)
	}
	report("\n下一步：\n")
	report("  1. 在 .agents/models.json 里写一条模型（见上方片段）\n")
	report("  2. heron --serve                   启动服务，默认 http://127.0.0.1:8080\n")
	report("\n（可选）heron --check-config         启动前校验一次定义\n")
	report("\n入口是 help。要加角色或改编排，起服务后把消息发给 @meta。\n")
	return nil
}
