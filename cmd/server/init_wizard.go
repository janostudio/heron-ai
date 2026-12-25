package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// heron init in a terminal is a short wizard: confirm the directory, write the
// preset, then offer to write models.json by asking for the four values a
// model entry needs. Non-interactive runs (CI, piping, --yes) keep the printed
// guide from runInit.
func runInitWizard(args []string, stdin io.Reader, stdout io.Writer) error {
	dirArg := ""
	force := false
	for _, arg := range args {
		switch arg {
		case "--force", "-f":
			force = true
		case "--yes", "-y":
		case "-h", "--help":
			_, _ = fmt.Fprintln(stdout, "usage: heron init [--force] [--yes] [dir]")
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("unknown flag %q", arg)
			}
			dirArg = arg
		}
	}

	prompter := &initPrompter{reader: bufio.NewReader(stdin), out: stdout}
	_, _ = fmt.Fprintln(stdout, "Heron AI 工作区初始化：确认目录 → 创建预置文件 → 配置模型。")

	if dirArg != "" {
		root, err := resolveInitDir(dirArg)
		if err != nil {
			return err
		}
		prompter.root = root
	} else {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		answer, err := prompter.ask("工作区目录（回车使用当前目录）", cwd)
		if err != nil {
			return err
		}
		root, err := resolveInitDir(answer)
		if err != nil {
			return err
		}
		prompter.root = root
	}

	_, _ = fmt.Fprintf(stdout, "\n工作区目录：%s\n\n", prompter.root)
	written, kept, err := writeWorkspaceFiles(prompter.root, force)
	if err != nil {
		return err
	}
	for _, rel := range written {
		_, _ = fmt.Fprintf(stdout, "  created  %s\n", rel)
	}
	for _, rel := range kept {
		_, _ = fmt.Fprintf(stdout, "  kept     %s（已存在，--force 覆盖）\n", rel)
	}

	modelsPath := filepath.Join(prompter.root, ".agents", "models.json")
	if _, statErr := os.Stat(modelsPath); statErr == nil {
		_, _ = fmt.Fprintln(stdout, "  kept     .agents/models.json（已存在，未改动）")
		printInitNextSteps(stdout, prompter.root)
		return nil
	}

	configure, err := prompter.confirm("现在配置模型吗？（写入 .agents/models.json）", true)
	if err != nil {
		return err
	}
	if !configure {
		_, _ = fmt.Fprintln(stdout, "  跳过模型配置。稍后按 docs/configuration/models.md 写 .agents/models.json，或重新运行 heron init。")
		printInitNextSteps(stdout, prompter.root)
		return nil
	}
	if err := prompter.configureModel(modelsPath); err != nil {
		return err
	}
	printInitNextSteps(stdout, prompter.root)
	return nil
}

type initPrompter struct {
	reader *bufio.Reader
	out    io.Writer
	root   string
}

func (p *initPrompter) readLine() (string, error) {
	line, err := p.reader.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", err
	}
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func (p *initPrompter) ask(prompt, def string) (string, error) {
	if def != "" {
		_, _ = fmt.Fprintf(p.out, "%s [%s]: ", prompt, def)
	} else {
		_, _ = fmt.Fprintf(p.out, "%s: ", prompt)
	}
	value, err := p.readLine()
	if err != nil {
		return "", err
	}
	if value == "" {
		return def, nil
	}
	return value, nil
}

func (p *initPrompter) confirm(prompt string, defaultYes bool) (bool, error) {
	hint := "Y/n"
	if !defaultYes {
		hint = "y/N"
	}
	_, _ = fmt.Fprintf(p.out, "%s [%s]: ", prompt, hint)
	value, err := p.readLine()
	if err != nil {
		return false, err
	}
	switch strings.ToLower(value) {
	case "":
		return defaultYes, nil
	case "y", "yes", "是":
		return true, nil
	case "n", "no", "否":
		return false, nil
	default:
		return defaultYes, nil
	}
}

type initModelEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"api_key"`
	Stream   bool   `json:"stream,omitempty"`
}

type initModelDocument struct {
	Model  string           `json:"model"`
	Models []initModelEntry `json:"models"`
}

func (p *initPrompter) configureModel(modelsPath string) error {
	_, _ = fmt.Fprintln(p.out, "\n配置模型（写入 .agents/models.json）：")
	_, _ = fmt.Fprintln(p.out, "  1) OpenAI 兼容（openai_chat）")
	_, _ = fmt.Fprintln(p.out, "  2) Anthropic（anthropic_messages）")
	choice, err := p.ask("选择协议", "1")
	if err != nil {
		return err
	}
	protocol := "openai_chat"
	defaultBase := "https://api.openai.com/v1"
	envName := "OPENAI_API_KEY"
	modelHint := "例如 gpt-4o-mini"
	switch strings.ToLower(choice) {
	case "1", "openai", "openai_chat":
	case "2", "anthropic", "anthropic_messages", "claude":
		protocol = "anthropic_messages"
		defaultBase = "https://api.anthropic.com/v1"
		envName = "ANTHROPIC_API_KEY"
		modelHint = "例如 claude-sonnet-4-5"
	default:
		return fmt.Errorf("无法识别的协议选择 %q（填 1 或 2）", choice)
	}

	baseURL, err := p.ask("接口地址 base_url", defaultBase)
	if err != nil {
		return err
	}
	name := ""
	for strings.TrimSpace(name) == "" {
		name, err = p.ask("模型名 name（"+modelHint+"）", "")
		if err != nil {
			return err
		}
		if strings.TrimSpace(name) == "" {
			_, _ = fmt.Fprintln(p.out, "  模型名不能为空。")
		}
	}
	name = strings.TrimSpace(name)

	apiKey, err := p.ask("API Key（回车则引用环境变量 ${"+envName+"}）", "${"+envName+"}")
	if err != nil {
		return err
	}
	if apiKey != "${"+envName+"}" {
		_, _ = fmt.Fprintln(p.out, "  注意：key 将写入 .agents/models.json（权限 600），请勿提交到版本库。")
	}

	document := initModelDocument{
		Model: name,
		Models: []initModelEntry{{
			ID:       name,
			Name:     name,
			Protocol: protocol,
			BaseURL:  baseURL,
			APIKey:   apiKey,
			// OpenAI-compatible gateways commonly reject a non-streaming chat
			// request, and the provider only streams when the profile says so.
			Stream: protocol == "openai_chat",
		}},
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(modelsPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(modelsPath, append(encoded, '\n'), 0o600); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(p.out, "  created  .agents/models.json（默认模型：%s，协议：%s）\n", name, protocol)
	return nil
}

func resolveInitDir(input string) (string, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		input = "."
	}
	if input == "~" || strings.HasPrefix(input, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			input = filepath.Join(home, strings.TrimPrefix(input, "~"))
		}
	}
	root, err := filepath.Abs(input)
	if err != nil {
		return "", err
	}
	if info, statErr := os.Stat(root); statErr == nil && !info.IsDir() {
		return "", fmt.Errorf("%s 是一个文件，不是目录", root)
	}
	return root, nil
}

func printInitNextSteps(out io.Writer, root string) {
	_, _ = fmt.Fprintf(out, "\n下一步（在工作区根目录 %s）：\n", root)
	_, _ = fmt.Fprintln(out, "\n终端里直接对话（默认读 .agents/flows/default.yml）：")
	_, _ = fmt.Fprintln(out, "  heron                              打开交互界面（TUI）")
	_, _ = fmt.Fprintln(out, "  heron --prompt \"你好\"              跑一轮就退出，适合脚本")
	_, _ = fmt.Fprintln(out, "  heron --session <会话 id>          恢复已有会话；heron --list 可以先列出再选择")
	_, _ = fmt.Fprintln(out, "  heron --model <模型名>             临时换默认模型")
	_, _ = fmt.Fprintln(out, "\n起服务（Web UI + HTTP API）：")
	_, _ = fmt.Fprintln(out, "  heron --serve                      监听 127.0.0.1:8080，浏览器打开 http://127.0.0.1:8080")
	_, _ = fmt.Fprintln(out, "  heron --serve --port 9000          换端口")
	_, _ = fmt.Fprintln(out, "  heron --serve --host 0.0.0.0 --auth-token \"$HERON_SERVE_TOKEN\"")
	_, _ = fmt.Fprintln(out, "                                     对外监听必须给 --auth-token 或先 export HERON_SERVE_TOKEN")
	_, _ = fmt.Fprintln(out, "  heron --serve --im all             同时接入 settings.json 里配置的 IM 实例（或 --im wecom）")
	_, _ = fmt.Fprintln(out, "\n入口是 help。要加角色或改编排，起服务后把消息发给 @meta（终端里是 @meta）。")
}
