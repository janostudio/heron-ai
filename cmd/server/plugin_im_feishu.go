package main

// 平台注册在这里而不是平台包的 init 里：注册表依赖 core，让平台包反向依赖
// 注册表会把它和通用层绑在一起，拆出独立进程时不好搬。

import (
	"github.com/heron-ai/heron-engine/internal/transport/im/platform/feishu"
	"github.com/heron-ai/heron-engine/internal/transport/im/registry"
)

func init() {
	registry.Register(feishu.PlatformName, feishu.New)
}
