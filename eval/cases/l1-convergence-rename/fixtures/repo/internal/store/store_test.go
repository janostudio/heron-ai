package store

import (
	"testing"

	"example.com/fixture/internal/config"
)

func TestLookup(t *testing.T) {
	cfg, err := config.ParseConfig(map[string]string{"host": "localhost"})
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	s := New(cfg)
	if !s.Lookup(Query{Key: "a"}) {
		t.Fatal("expected lookup to match")
	}
}
