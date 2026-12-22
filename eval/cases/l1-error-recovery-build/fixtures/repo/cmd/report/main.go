package main

import (
	"fmt"

	"example.com/buildfixture/internal/report"
	"example.com/buildfixture/internal/version"
)

func main() {
	fmt.Println(version.Version, report.Total([]int{1, 2}))
}
