package config

import (
	"encoding/json"
	"os"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// LoadServerSettings 读取 .agents/settings.json 的 server 段。
//
// 段缺失返回零值：由调用方回落到内置默认（127.0.0.1:8080）。令牌支持
// ${ENV}，与 im 段一致——不要把长期令牌写进文件。
func (l *ConfigLoader) LoadServerSettings() types.ServerConfig {
	data, present := l.settingsBytes()
	if !present {
		return types.ServerConfig{}
	}
	var raw struct {
		Server types.ServerConfig `json:"server"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return types.ServerConfig{}
	}
	cfg := raw.Server.WithDefaults()
	cfg.Token = os.ExpandEnv(cfg.Token)
	return cfg
}
