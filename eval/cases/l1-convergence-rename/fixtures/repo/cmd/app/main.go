package main

import (
	"fmt"
	"os"

	"example.com/fixture/internal/cli"
)

func main() {
	if err := cli.Run(cli.Flags(os.Args[1:]), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
