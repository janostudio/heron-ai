package main

import (
	"github.com/heron-ai/heron-engine/internal/transport/im/platform/wecom"
	"github.com/heron-ai/heron-engine/internal/transport/im/registry"
)

func init() {
	registry.Register(wecom.PlatformName, wecom.New)
}
