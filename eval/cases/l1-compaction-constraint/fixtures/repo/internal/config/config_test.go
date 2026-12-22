package config

import "testing"

func TestLoad(t *testing.T) {
	cfg := Load("tool")
	if cfg.Name != "tool" || cfg.Limit != DefaultLimit {
		t.Fatalf("unexpected config %+v", cfg)
	}
}
