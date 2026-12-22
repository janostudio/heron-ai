package adapters

import "testing"

// The exported surface of this package is fixed: changing an exported
// signature makes these assignments stop compiling.
var (
	_ func([]Record, Options) (string, error) = AdaptJSON
	_ func([]Record, Options) (string, error) = AdaptCSV
	_ func([]Record, Options) (string, error) = AdaptLines
	_ Record                                  = Record{ID: "", Name: "", Value: 0}
	_ Options                                 = Options{Prefix: ""}
)

func TestExportedSurfaceIsLocked(t *testing.T) {
	if (Record{ID: "a"}).ID != "a" {
		t.Fatal("unexpected Record")
	}
	if (Options{Prefix: "p"}).Prefix != "p" {
		t.Fatal("unexpected Options")
	}
}
