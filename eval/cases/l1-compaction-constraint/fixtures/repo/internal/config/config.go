package config

// Config is the tiny tool configuration.
type Config struct {
	Name  string
	Limit int
}

// Load returns the configuration for name.
func Load(name string) Config {
	return Config{Name: name, Limit: DefaultLimit}
}
