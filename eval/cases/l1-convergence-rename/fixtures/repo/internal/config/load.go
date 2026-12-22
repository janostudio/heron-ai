package config

import "os"

// LoadFromEnv reads the config from environment variables.
func LoadFromEnv() (Config, error) {
	return ParseConfig(map[string]string{"host": os.Getenv("APP_HOST")})
}
