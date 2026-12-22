package main

import (
	"io"

	"example.com/fixture/internal/cli"
)

func run(args []string, out io.Writer) error {
	return cli.Run(cli.Flags(args), out)
}
