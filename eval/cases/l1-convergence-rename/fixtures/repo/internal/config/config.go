package config

import "fmt"

// Config carries the runtime settings loaded from the environment.
type Config struct {
	Host string
	Port int
}

// ParseConfig builds a Config from the given key/value pairs.
func ParseConfig(values map[string]string) (Config, error) {
	host := values["host"]
	if host == "" {
		return Config{}, fmt.Errorf("host is required")
	}
	return Config{Host: host, Port: 8080}, nil
}
