package config

// Merge fills empty fields of base from override.
func Merge(base, override Config) Config {
	if base.Host == "" {
		base.Host = override.Host
	}
	if base.Port == 0 {
		base.Port = override.Port
	}
	return base
}
