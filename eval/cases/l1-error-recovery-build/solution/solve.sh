#!/bin/sh
set -eu

cd "${1:-.}"

cat > internal/report/sum.go <<'EOF'
package report

// sumValues returns the sum of the values.
func sumValues(values []int) int {
	total := 0
	for _, value := range values {
		total += value
	}
	return total
}
EOF
