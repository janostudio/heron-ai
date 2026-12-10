package types

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// IMConfig 是 settings.json 中 im 数组的一项，表示一个 bot 实例。
//
// 一个实例一个凭证，一个实例一条长连接。多个实例可以同时存在（不同 bot），
// 但同一个 bot 重复配置会被启动校验拒绝——否则两个进程会抢同一条连接。
type IMConfig struct {
	Platform string `json:"platform"`
	// Credentials 的键随平台不同：飞书是 app_id/app_secret，企微是 bot_id/bot_secret。
	// 值支持 ${ENV}，由加载层展开，避免把密钥写进文件。
	Credentials map[string]string `json:"credentials"`
	// Allow 是白名单，可混填用户与群标识（飞书 ou_/oc_，企微 userid/chatid）。
	// 留空表示不允许任何人，启动校验会直接拒绝。
	Allow []string `json:"allow"`
	// ShowThinking 控制过程中是否展示动作轨迹；nil 按 true 处理。
	// 结果出来后隐藏轨迹是默认行为，不由此开关控制。
	ShowThinking *bool `json:"show_thinking,omitempty"`
}

// ThinkingEnabled 返回过程轨迹开关的生效值。
func (c IMConfig) ThinkingEnabled() bool {
	return c.ShowThinking == nil || *c.ShowThinking
}

// InstanceID 是实例标识，形如 "feishu:1a2b3c4d"。
//
// 用凭证指纹而不是用户填的名字：用户少配一个字段，且同一个 bot 配两遍时
// 指纹相同，重复检测不需要额外信息。指纹只取哈希前 8 位，不泄露密钥。
func (c IMConfig) InstanceID() string {
	keys := make([]string, 0, len(c.Credentials))
	for k := range c.Credentials {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte(c.Platform))
	for _, k := range keys {
		h.Write([]byte{0})
		h.Write([]byte(k))
		h.Write([]byte{'='})
		h.Write([]byte(c.Credentials[k]))
	}
	return fmt.Sprintf("%s:%s", c.Platform, hex.EncodeToString(h.Sum(nil))[:8])
}

// CredentialFingerprint 用于重复检测：同平台同指纹即视为同一个 bot。
func (c IMConfig) CredentialFingerprint() string {
	id := c.InstanceID()
	if _, fp, ok := strings.Cut(id, ":"); ok {
		return fp
	}
	return id
}
