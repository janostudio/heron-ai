// Package registry 维护"配置里的 platform 名 → 平台构造函数"的映射。
//
// 注册发生在编译期：平台包在自己的 init 里注册，cmd 通过空导入决定编入哪些。
// 没有运行时插件加载，因此配置里写了未编入的平台时能在启动校验阶段直接报错。
package registry

import (
	"fmt"
	"sort"
	"sync"

	"github.com/heron-ai/heron-engine/internal/transport/im/core"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Constructor 用一条 im 配置构造平台实例。
type Constructor func(cfg types.IMConfig) (port.Platform, error)

var (
	mu        sync.RWMutex
	factories = map[string]Constructor{}
)

// Register 由平台包在 init 里调用。
func Register(name string, c Constructor) {
	mu.Lock()
	defer mu.Unlock()
	if name == "" || c == nil {
		return
	}
	factories[name] = c
}

// Known 返回当前二进制里可用的平台名，用于配置校验与错误提示。
func Known() []string {
	mu.RLock()
	defer mu.RUnlock()
	names := make([]string, 0, len(factories))
	for name := range factories {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Build 为每条配置构造平台实例，返回可直接交给 core.Engine 的条目。
func Build(cfgs []types.IMConfig) ([]core.Entry, error) {
	mu.RLock()
	defer mu.RUnlock()
	entries := make([]core.Entry, 0, len(cfgs))
	for _, cfg := range cfgs {
		ctor, ok := factories[cfg.Platform]
		if !ok {
			return nil, fmt.Errorf("im: platform %q is not compiled into this build", cfg.Platform)
		}
		platform, err := ctor(cfg)
		if err != nil {
			return nil, err
		}
		entries = append(entries, core.Entry{Config: cfg, Platform: platform})
	}
	return entries, nil
}
