package evalrun

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ModelEndpoint is the endpoint the eval runner writes into a scaffold
// workspace's .agents/models.json. Entry keeps every extra field of a
// models.json registry entry (context window, reasoning options, ...) so the
// benchmark evaluates the same model profile the operator configured.
type ModelEndpoint struct {
	Model    string
	Protocol string
	BaseURL  string
	APIKey   string
	Entry    map[string]any
}

type evalConfig struct {
	Model    string
	BaseURL  string
	APIKey   string
	Protocol string
	Models   []map[string]any
	Arm      string
	Epochs   *int
	Timeout  *float64
	Output   string
}

var envRefPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandEnvRefs(value string) (string, error) {
	if !strings.Contains(value, "${") {
		return value, nil
	}
	var expandErr error
	out := envRefPattern.ReplaceAllStringFunc(value, func(token string) string {
		name := envRefPattern.FindStringSubmatch(token)[1]
		replacement := os.Getenv(name)
		if replacement == "" && expandErr == nil {
			expandErr = fmt.Errorf("environment variable %s referenced by eval config is not set", name)
		}
		return replacement
	})
	if expandErr != nil {
		return "", expandErr
	}
	return out, nil
}

// findEvalConfigPath returns the config path or "" when none exists.
func findEvalConfigPath(explicit string) (string, error) {
	if explicit != "" {
		path, err := filepath.Abs(explicit)
		if err != nil {
			return "", err
		}
		if info, statErr := os.Stat(path); statErr != nil || info.IsDir() {
			return "", fmt.Errorf("config file not found: %s", explicit)
		}
		return path, nil
	}
	candidates := []string{
		filepath.Join("eval", "config.local.json"),
		filepath.Join(".agents", "models.json"),
	}
	for _, candidate := range candidates {
		path, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
			return path, nil
		}
	}
	return "", nil
}

func loadEvalConfig(explicit string) (evalConfig, string, error) {
	path, err := findEvalConfigPath(explicit)
	if err != nil || path == "" {
		return evalConfig{}, "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return evalConfig{}, "", fmt.Errorf("cannot read eval config %s: %v", path, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return evalConfig{}, "", fmt.Errorf("eval config %s must be a JSON object: %v", path, err)
	}
	cfg := evalConfig{}
	if value, ok := fields["model"]; ok {
		_ = json.Unmarshal(value, &cfg.Model)
	}
	if value, ok := fields["base_url"]; ok {
		_ = json.Unmarshal(value, &cfg.BaseURL)
	}
	if value, ok := fields["api_key"]; ok {
		_ = json.Unmarshal(value, &cfg.APIKey)
	}
	if value, ok := fields["protocol"]; ok {
		_ = json.Unmarshal(value, &cfg.Protocol)
	}
	if value, ok := fields["arm"]; ok {
		if err := json.Unmarshal(value, &cfg.Arm); err != nil {
			return evalConfig{}, path, fmt.Errorf("eval config arm must be a string")
		}
	}
	if value, ok := fields["output"]; ok {
		_ = json.Unmarshal(value, &cfg.Output)
	}
	if value, ok := fields["epochs"]; ok {
		var epochs int
		if err := json.Unmarshal(value, &epochs); err != nil {
			return evalConfig{}, path, fmt.Errorf("eval config epochs must be a positive integer")
		}
		cfg.Epochs = &epochs
	}
	if value, ok := fields["timeout"]; ok {
		var timeout float64
		if err := json.Unmarshal(value, &timeout); err != nil {
			return evalConfig{}, path, fmt.Errorf("eval config timeout must be a positive number")
		}
		cfg.Timeout = &timeout
	}
	if value, ok := fields["models"]; ok {
		var entries []map[string]any
		if err := json.Unmarshal(value, &entries); err != nil || len(entries) == 0 {
			return evalConfig{}, path, fmt.Errorf("eval config models must be a non-empty list of objects")
		}
		cfg.Models = entries
	}
	return cfg, path, nil
}

func resolveModel(config evalConfig, modelArg string) (string, *ModelEndpoint, error) {
	model := strings.TrimSpace(modelArg)
	if model == "" {
		model = strings.TrimSpace(config.Model)
	}
	if len(config.Models) > 0 {
		var entry map[string]any
		if model != "" {
			for _, item := range config.Models {
				name := asString(item["name"])
				id := asString(item["id"])
				if model == name || model == id {
					entry = item
					break
				}
			}
			if entry == nil {
				return "", nil, fmt.Errorf("model %q is not listed in the eval config's models", model)
			}
		} else {
			return "", nil, fmt.Errorf(`model is required: pass --model or set "model" in eval config`)
		}
		baseURL := asString(entry["base_url"])
		apiKey := asString(entry["api_key"])
		protocol := asString(entry["protocol"])
		if protocol == "" {
			protocol = "openai_chat"
		}
		expandedBase, err := expandEnvRefs(baseURL)
		if err != nil {
			return "", nil, err
		}
		expandedKey, err := expandEnvRefs(apiKey)
		if err != nil {
			return "", nil, err
		}
		if expandedBase == "" || expandedKey == "" {
			return "", nil, fmt.Errorf("missing model endpoint: set base_url / api_key in eval config")
		}
		return model, &ModelEndpoint{
			Model:    model,
			Protocol: protocol,
			BaseURL:  expandedBase,
			APIKey:   expandedKey,
			Entry:    entry,
		}, nil
	}
	if model == "" {
		return "", nil, fmt.Errorf(`model is required: pass --model or set "model" in eval config`)
	}
	protocol := config.Protocol
	if protocol == "" {
		protocol = "openai_chat"
	}
	expandedBase, err := expandEnvRefs(config.BaseURL)
	if err != nil {
		return "", nil, err
	}
	expandedKey, err := expandEnvRefs(config.APIKey)
	if err != nil {
		return "", nil, err
	}
	if expandedBase == "" || expandedKey == "" {
		return "", nil, fmt.Errorf("missing model endpoint: set base_url / api_key in eval config")
	}
	return model, &ModelEndpoint{
		Model:    model,
		Protocol: protocol,
		BaseURL:  expandedBase,
		APIKey:   expandedKey,
	}, nil
}

// workspaceModelName labels a user-workspace run with the model the workspace
// selects.
func workspaceModelName(workspace string) string {
	raw, err := os.ReadFile(filepath.Join(workspace, ".agents", "models.json"))
	if err != nil {
		return ""
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return ""
	}
	if model := asString(data["model"]); model != "" {
		return model
	}
	if models, ok := data["models"].([]any); ok && len(models) > 0 {
		if first, ok := models[0].(map[string]any); ok {
			if name := asString(first["name"]); name != "" {
				return name
			}
			return asString(first["id"])
		}
	}
	return ""
}

type runDefaults struct {
	Arm     string
	Epochs  int
	Timeout float64
	Output  string
}

func resolveRunDefaults(config evalConfig, armArg string, epochsArg int, timeoutArg float64, outputArg string, allUser bool, workspace string) (runDefaults, error) {
	arm := strings.TrimSpace(armArg)
	if arm == "" {
		arm = strings.TrimSpace(config.Arm)
	}
	if arm == "" {
		if allUser {
			arm = "keep"
		} else {
			arm = "repl-on"
		}
	}
	if arm != "repl-on" && arm != "repl-off" && arm != "keep" {
		return runDefaults{}, fmt.Errorf("arm must be one of [repl-on repl-off keep], got %q", arm)
	}
	if arm == "keep" && !allUser {
		return runDefaults{}, fmt.Errorf(`arm "keep" only applies when every case uses scaffold "user"`)
	}
	epochs := epochsArg
	if epochs == 0 {
		if config.Epochs != nil {
			epochs = *config.Epochs
		} else {
			epochs = 1
		}
	}
	if epochs < 1 {
		return runDefaults{}, fmt.Errorf("epochs must be a positive integer, got %d", epochs)
	}
	timeout := timeoutArg
	if timeout == 0 {
		if config.Timeout != nil {
			timeout = *config.Timeout
		} else {
			timeout = 600
		}
	}
	if timeout <= 0 {
		return runDefaults{}, fmt.Errorf("timeout must be a positive number, got %v", timeout)
	}
	output := outputArg
	if output == "" {
		output = strings.TrimSpace(config.Output)
	}
	if output == "" {
		if allUser {
			output = filepath.Join(workspace, ".agents", "data", "evals", "runs")
		} else {
			output = filepath.Join("eval", "runs")
		}
	}
	return runDefaults{Arm: arm, Epochs: epochs, Timeout: timeout, Output: output}, nil
}
