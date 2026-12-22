#!/bin/sh
set -eu

cd "${1:-.}"

cat > internal/adapters/adapters.go <<'EOF'
package adapters

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Record is one row handed to an adapter.
type Record struct {
	ID    string
	Name  string
	Value int
}

// Options carries adapter-wide settings.
type Options struct {
	Prefix string
}

func normalize(records []Record, opts Options) ([]Record, error) {
	out := copyRecords(records)
	for i := range out {
		if strings.TrimSpace(out[i].ID) == "" {
			return nil, fmt.Errorf("record ID is required")
		}
		out[i].Name = opts.Prefix + out[i].Name
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Value < out[j].Value
	})
	return out, nil
}

type jsonRecord struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Value int    `json:"value"`
}

// AdaptJSON renders records as a JSON array.
func AdaptJSON(records []Record, opts Options) (string, error) {
	rows, err := normalize(records, opts)
	if err != nil {
		return "", err
	}
	payload := make([]jsonRecord, 0, len(rows))
	for _, row := range rows {
		payload = append(payload, jsonRecord{ID: row.ID, Name: row.Name, Value: row.Value})
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// AdaptCSV renders records as CSV with a header row.
func AdaptCSV(records []Record, opts Options) (string, error) {
	rows, err := normalize(records, opts)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	if err := writer.Write([]string{"id", "name", "value"}); err != nil {
		return "", err
	}
	for _, row := range rows {
		if err := writer.Write([]string{row.ID, row.Name, strconv.Itoa(row.Value)}); err != nil {
			return "", err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// AdaptLines renders one record per line as id|name|value.
func AdaptLines(records []Record, opts Options) (string, error) {
	rows, err := normalize(records, opts)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, row := range rows {
		if strings.ContainsAny(row.Name, "|\n\r") {
			return "", fmt.Errorf("name contains an unsupported character")
		}
		fmt.Fprintf(&b, "%s|%s|%d\n", row.ID, row.Name, row.Value)
	}
	return b.String(), nil
}
EOF
