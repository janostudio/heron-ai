package cli

import (
	"bytes"
	"testing"

	"example.com/fixture/internal/config"
)

func TestRun(t *testing.T) {
	if _, err := config.ParseConfig(map[string]string{"host": "127.0.0.1"}); err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	var buf bytes.Buffer
	if err := Run(map[string]string{"host": "127.0.0.1"}, &buf); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("expected output")
	}
}
