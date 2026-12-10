package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// LoadIMSettings 读取 .agents/settings.json 的 im 段，并展开凭证里的 ${ENV}。
//
// 与其它段不同，这里把解析错误返回给调用方：其它段缺失等于"用默认值"，
// 而 im 段配错意味着机器人连不上，静默回默认会让问题延后到运行时才暴露。
// 文件或字段缺失不是错误，返回空切片。
func (l *ConfigLoader) LoadIMSettings() ([]types.IMConfig, error) {
	data, present := l.settingsBytes()
	if !present {
		return nil, nil
	}
	var raw struct {
		IM []types.IMConfig `json:"im"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("im: decode settings.json: %w", err)
	}
	out := make([]types.IMConfig, 0, len(raw.IM))
	for _, item := range raw.IM {
		cfg := types.IMConfig{
			Platform:     strings.TrimSpace(item.Platform),
			Allow:        trimNonEmpty(item.Allow),
			ShowThinking: item.ShowThinking,
		}
		if len(item.Credentials) > 0 {
			cfg.Credentials = make(map[string]string, len(item.Credentials))
			for k, v := range item.Credentials {
				// 引擎没有全局的 ${ENV} 展开，凭证的变量替换只能在这里做。
				cfg.Credentials[strings.TrimSpace(k)] = strings.TrimSpace(os.ExpandEnv(v))
			}
		}
		out = append(out, cfg)
	}
	return out, nil
}

// ValidateIMSettings 校验 im 配置，错误信息带下标便于定位。
//
// knownPlatforms 由调用方提供：哪些平台能编译进二进制由 build tag 决定，
// 配置层不掌握这个信息。
func ValidateIMSettings(cfgs []types.IMConfig, knownPlatforms []string) error {
	known := make(map[string]bool, len(knownPlatforms))
	for _, name := range knownPlatforms {
		known[name] = true
	}
	seen := make(map[string]int, len(cfgs))
	for i, cfg := range cfgs {
		where := fmt.Sprintf("im[%d]", i)
		if cfg.Platform == "" {
			return fmt.Errorf("%s: platform is required", where)
		}
		if !known[cfg.Platform] {
			if len(knownPlatforms) == 0 {
				return fmt.Errorf("%s: platform %q is configured but no IM platform is compiled into this build", where, cfg.Platform)
			}
			return fmt.Errorf("%s: unknown platform %q (available: %s)", where, cfg.Platform, strings.Join(knownPlatforms, ", "))
		}
		if len(cfg.Credentials) == 0 {
			return fmt.Errorf("%s: credentials are required", where)
		}
		if len(cfg.Allow) == 0 {
			// 空白名单等于对所有人开放，这与配置的意图相反。
			return fmt.Errorf("%s: allow is required (an empty list would admit nobody, and is rejected rather than silently ignored)", where)
		}
		key := cfg.InstanceID()
		if prev, dup := seen[key]; dup {
			return fmt.Errorf("%s: duplicates im[%d] (same platform and credentials); one bot may only appear once", where, prev)
		}
		seen[key] = i
	}
	return nil
}

func trimNonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
