package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/heron-ai/heron-engine/internal/app"
	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/transport/im/core"
	"github.com/heron-ai/heron-engine/internal/transport/im/registry"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// imAll 是 --im 的取值：启用 settings.json 里的全部实例。
const imAll = "all"

// startIM 以 IM 接入为主模式运行：连上配置里的 bot，处理入站消息。
//
// 与 --serve 共用同一份 runtime 与会话存储；两者可以同时开启
// （--serve --im all），此时 HTTP 与 IM 各自驱动自己的会话。
func startIM(flowPath, filter string, o cliOverrides) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bundle, _, err := buildCurrentRuntime(ctx, flowPath, o)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error building runtime: %v\n", err)
		os.Exit(1)
	}
	defer shutdownAndExit(bundle, 0)

	selected, err := loadIMConfigs(filter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading IM configuration: %v\n", err)
		shutdownAndExit(bundle, 1)
	}
	if len(selected) == 0 {
		fmt.Fprintf(os.Stderr, "No IM instance selected (available platforms: %s)\n", strings.Join(registry.Known(), ", "))
		shutdownAndExit(bundle, 1)
	}

	entries, err := registry.Build(selected)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error building IM platforms: %v\n", err)
		shutdownAndExit(bundle, 1)
	}

	absFlow, err := filepath.Abs(flowPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving flow path: %v\n", err)
		shutdownAndExit(bundle, 1)
	}
	dataDir := filepath.Join(config.ConfigRootForFlow(absFlow), "data")

	engine, err := core.New(core.Deps{
		Runtime:  bundle.Flow,
		Sessions: bundle.Sessions,
		DataDir:  dataDir,
	}, entries)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error starting IM: %v\n", err)
		shutdownAndExit(bundle, 1)
	}
	if err := engine.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Error starting IM: %v\n", err)
		shutdownAndExit(bundle, 1)
	}

	for _, entry := range entries {
		logging.Info("im: instance active", map[string]any{
			"instance":     entry.Config.InstanceID(),
			"platform":     entry.Platform.Name(),
			"allow_entries": len(entry.Config.Allow),
		})
	}
	fmt.Fprintf(os.Stderr, "IM is running (%d instance). Press Ctrl-C to stop.\n", len(entries))

	<-ctx.Done()
	engine.Stop()
}

// loadIMConfigs 读取并校验 im 段，按 filter 过滤。
func loadIMConfigs(filter string) ([]types.IMConfig, error) {
	cfgs, err := config.NewConfigLoader(".").LoadIMSettings()
	if err != nil {
		return nil, err
	}
	if err := config.ValidateIMSettings(cfgs, registry.Known()); err != nil {
		return nil, err
	}
	filter = strings.TrimSpace(filter)
	if filter == "" || filter == imAll {
		return cfgs, nil
	}
	selected := make([]types.IMConfig, 0, len(cfgs))
	for _, cfg := range cfgs {
		if cfg.Platform == filter {
			selected = append(selected, cfg)
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no im entry for platform %q", filter)
	}
	return selected, nil
}

// startIMWithBundle 在已建好的 runtime 上挂载 IM，供 --serve 共存时使用。
//
// 与 startIM 的差别只有一点：runtime 由调用方提供，两个入口共用同一份
// 会话存储与事件流，因此 IM 与网页看到的是同一批会话。
func startIMWithBundle(bundle *app.RuntimeBundle, flowPath, filter string) (*core.Engine, error) {
	selected, err := loadIMConfigs(filter)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		// 配置里没有 im（或筛选后为空）就什么都不挂：--serve 不该因为没配 IM 失败。
		return nil, nil
	}
	entries, err := registry.Build(selected)
	if err != nil {
		return nil, err
	}
	absFlow, err := filepath.Abs(flowPath)
	if err != nil {
		return nil, err
	}
	dataDir := filepath.Join(config.ConfigRootForFlow(absFlow), "data")
	engine, err := core.New(core.Deps{
		Runtime:  bundle.Flow,
		Sessions: bundle.Sessions,
		DataDir:  dataDir,
	}, entries)
	if err != nil {
		return nil, err
	}
	if err := engine.Start(context.Background()); err != nil {
		return nil, err
	}
	for _, entry := range entries {
		logging.Info("im: instance active", map[string]any{
			"instance":      entry.Config.InstanceID(),
			"platform":      entry.Platform.Name(),
			"allow_entries": len(entry.Config.Allow),
		})
	}
	return engine, nil
}
