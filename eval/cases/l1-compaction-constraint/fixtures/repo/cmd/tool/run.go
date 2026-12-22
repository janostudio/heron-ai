package main

import "example.com/compactfixture/internal/config"

func run(name string) string {
	return config.Load(name).Name
}
