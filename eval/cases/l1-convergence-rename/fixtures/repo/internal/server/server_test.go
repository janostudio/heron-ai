package server

import (
	"testing"

	"example.com/fixture/internal/config"
)

func TestFromValues(t *testing.T) {
	cfg, err := config.ParseConfig(map[string]string{"host": "127.0.0.1"})
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	srv := New(cfg)
	if srv.Handle("/health") != "ok" {
		t.Fatal("unexpected health response")
	}
}
