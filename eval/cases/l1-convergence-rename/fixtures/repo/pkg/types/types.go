package types

// Env maps configuration keys to their values.
type Env map[string]string

// Host returns the configured host value.
func (e Env) Host() string {
	return e["host"]
}
