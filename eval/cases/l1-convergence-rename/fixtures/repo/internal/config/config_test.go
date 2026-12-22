package config

import "testing"

func TestParseConfig(t *testing.T) {
	cfg, err := ParseConfig(map[string]string{"host": "localhost"})
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Host != "localhost" {
		t.Fatalf("unexpected host %q", cfg.Host)
	}
}
