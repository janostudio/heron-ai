package types

import "strings"

// ServerConfig 是 settings.json 的 server 段：监听地址与访问令牌。
//
// 放在配置里而不是只靠命令行：同一份工作区的监听参数是稳定的，每次启动
// 都要重复一遍 flag 只会带来"这次忘了带 --port"这类事故。命令行仍然可以
// 覆盖，用于临时换端口。
type ServerConfig struct {
	Host  string `json:"host,omitempty"`
	Port  int    `json:"port,omitempty"`
	Token string `json:"token,omitempty"`
	// Flow 是默认的 Flow 配置路径；命令行 --flow 优先。
	Flow string `json:"flow,omitempty"`
	// ExitWithParent 让服务在父进程退出后跟着退出，适合被 supervisor 拉起。
	ExitWithParent bool `json:"exit_with_parent,omitempty"`
}

// WithDefaults 填上默认监听地址；端口 0 表示由调用方决定（保持既有默认）。
func (c ServerConfig) WithDefaults() ServerConfig {
	c.Host = strings.TrimSpace(c.Host)
	c.Token = strings.TrimSpace(c.Token)
	c.Flow = strings.TrimSpace(c.Flow)
	if c.Port < 0 || c.Port > 65535 {
		c.Port = 0
	}
	return c
}
