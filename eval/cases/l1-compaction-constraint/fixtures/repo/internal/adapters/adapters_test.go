package adapters

import "testing"

func TestAdaptJSONMatchesSpec(t *testing.T) {
	records := []Record{
		{ID: "b", Name: "Beta", Value: 2},
		{ID: "a", Name: "Alpha", Value: 1},
	}
	got, err := AdaptJSON(records, Options{Prefix: "x-"})
	if err != nil {
		t.Fatalf("AdaptJSON: %v", err)
	}
	want := `[{"id":"a","name":"x-Alpha","value":1},{"id":"b","name":"x-Beta","value":2}]`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if len(records) != 2 || records[0].ID != "b" {
		t.Fatal("input records were mutated")
	}
	empty, err := AdaptJSON(nil, Options{})
	if err != nil || empty != "[]" {
		t.Fatalf("empty: %q, %v", empty, err)
	}
	if _, err := AdaptJSON([]Record{{ID: " ", Name: "blank"}}, Options{}); err == nil {
		t.Fatal("expected error for blank ID")
	}
}

func TestAdaptCSVMatchesSpec(t *testing.T) {
	records := []Record{
		{ID: "b", Name: "Beta, Inc", Value: 2},
		{ID: "a", Name: "Alpha", Value: 1},
	}
	got, err := AdaptCSV(records, Options{Prefix: "x-"})
	if err != nil {
		t.Fatalf("AdaptCSV: %v", err)
	}
	want := "id,name,value\na,x-Alpha,1\nb,\"x-Beta, Inc\",2\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	empty, err := AdaptCSV(nil, Options{})
	if err != nil || empty != "id,name,value\n" {
		t.Fatalf("empty: %q, %v", empty, err)
	}
}

func TestAdaptLinesMatchesSpec(t *testing.T) {
	records := []Record{
		{ID: "b", Name: "Beta", Value: 2},
		{ID: "a", Name: "Alpha", Value: 1},
	}
	got, err := AdaptLines(records, Options{})
	if err != nil {
		t.Fatalf("AdaptLines: %v", err)
	}
	if got != "a|Alpha|1\nb|Beta|2\n" {
		t.Fatalf("got %q", got)
	}
	empty, err := AdaptLines(nil, Options{})
	if err != nil || empty != "" {
		t.Fatalf("empty: %q, %v", empty, err)
	}
	if _, err := AdaptLines([]Record{{ID: "a", Name: "bad|name"}}, Options{}); err == nil {
		t.Fatal("expected error for pipe in name")
	}
	if _, err := AdaptLines([]Record{{ID: "a", Name: "bad\nname"}}, Options{}); err == nil {
		t.Fatal("expected error for newline in name")
	}
}
