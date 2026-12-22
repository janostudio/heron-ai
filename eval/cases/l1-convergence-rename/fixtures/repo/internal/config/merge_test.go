package config

import "testing"

func TestMerge(t *testing.T) {
	got := Merge(Config{Host: "a"}, Config{Host: "b", Port: 8080})
	if got.Host != "a" || got.Port != 8080 {
		t.Fatalf("unexpected merge result %+v", got)
	}
}
