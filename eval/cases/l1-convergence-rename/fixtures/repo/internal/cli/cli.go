package cli

import (
	"fmt"
	"io"

	"example.com/fixture/internal/config"
)

// Run parses values and prints the address the server would listen on.
func Run(values map[string]string, out io.Writer) error {
	cfg, err := config.ParseConfig(values)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "listening on %s:%d\n", cfg.Host, cfg.Port)
	return err
}
