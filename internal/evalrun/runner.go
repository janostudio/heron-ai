package evalrun

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/workspace"
)

// Result is one sample's result.json.
type Result struct {
	SampleID             string         `json:"sample_id"`
	Arm                  string         `json:"arm"`
	Model                string         `json:"model"`
	HeronBin             string         `json:"heron_bin"`
	HeronVersion         string         `json:"heron_version"`
	HeronCommit          string         `json:"heron_commit"`
	HeronDirty           bool           `json:"heron_dirty"`
	CasesHash            string         `json:"cases_hash"`
	ConfigPath           string         `json:"config_path,omitempty"`
	Epoch                int            `json:"epoch"`
	RunID                string         `json:"run_id"`
	ExecutionValid       bool           `json:"execution_valid"`
	InvalidReasons       []string       `json:"invalid_reasons"`
	Checks               []CheckResult  `json:"checks"`
	Quality              float64        `json:"quality"`
	Passed               bool           `json:"passed"`
	Tokens               map[string]any `json:"tokens"`
	ModelRounds          int            `json:"model_rounds"`
	ToolCalls            int            `json:"tool_calls"`
	TopLevelToolCalls    int            `json:"top_level_tool_calls"`
	ScriptSteps          int            `json:"script_steps"`
	PromptTokensPerRound float64        `json:"prompt_tokens_per_round"`
	CacheHitTokens       int            `json:"cache_hit_tokens"`
	StopReason           string         `json:"stop_reason"`
	SessionID            string         `json:"session_id"`
	Target               map[string]any `json:"target"`
	Level                string         `json:"level"`
	Fixture              string         `json:"fixture"`
	DurationMS           int            `json:"duration_ms"`
	RunDir               string         `json:"run_dir"`
}

// RunOptions carries one resolved `heron eval run` invocation.
type RunOptions struct {
	CasesDir      string
	Cases         []Case
	Workspace     string
	Output        string
	Arm           string
	Model         string
	Endpoint      *ModelEndpoint
	Epochs        int
	Timeout       time.Duration
	VerifyTimeout time.Duration
	Executable    string
	Version       string
	ScaffoldsRoot string
	CodeCommit    string
	CodeDirty     bool
	CasesHash     string
	ConfigPath    string
}

var levelByKind = map[string]string{"agent": "l1", "team": "l2", "flow": "l3"}

func randomSuffix() string {
	buffer := make([]byte, 3)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("%06x", time.Now().UnixNano()&0xffffff)
	}
	return hex.EncodeToString(buffer)
}

// Run executes every case for every epoch and writes the run tree.
func Run(opts RunOptions) ([]Result, error) {
	var all []Result
	for epoch := 0; epoch < opts.Epochs; epoch++ {
		for _, sample := range opts.Cases {
			result := runSample(sample, opts, epoch)
			all = append(all, result)
		}
	}
	return all, nil
}

func runSample(sample Case, opts RunOptions, epoch int) Result {
	result := Result{
		SampleID:       sample.ID,
		Arm:            opts.Arm,
		Model:          opts.Model,
		HeronBin:       opts.Executable,
		HeronVersion:   opts.Version,
		HeronCommit:    opts.CodeCommit,
		HeronDirty:     opts.CodeDirty,
		CasesHash:      opts.CasesHash,
		ConfigPath:     opts.ConfigPath,
		Epoch:          epoch,
		ExecutionValid: false,
		InvalidReasons: []string{},
		Checks:         []CheckResult{},
		Tokens:         map[string]any{},
		Target:         map[string]any{},
	}
	if sample.Heron.Scaffold == "user" && sample.Heron.Target != nil {
		result.Target = map[string]any{"kind": sample.Heron.Target.Kind, "name": sample.Heron.Target.Name}
		result.Level = levelByKind[sample.Heron.Target.Kind]
		result.Fixture = sample.Heron.Fixture
	}
	safeID := strings.Trim(sample.ID, ".")
	if safeID == "" {
		safeID = "sample"
	}
	result.RunID = fmt.Sprintf("%s-%s-e%d-%s", safeID, opts.Arm, epoch, randomSuffix())
	runDir := filepath.Join(opts.Output, safeID, opts.Arm, result.RunID)
	runDir, _ = filepath.Abs(runDir)
	runWorkspace := filepath.Join(runDir, "workspace")
	result.RunDir = runDir
	started := time.Now()

	if err := os.MkdirAll(runDir, 0o755); err != nil {
		result.InvalidReasons = append(result.InvalidReasons, fmt.Sprintf("solver error: %v", err))
		return finishSample(result, runDir, runWorkspace, sample, opts, started)
	}

	var reasons []string
	flow := ".agents/flows/default.yml"
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				result.InvalidReasons = append(result.InvalidReasons, fmt.Sprintf("solver error: %v", recovered))
			}
		}()
		casesRoot, _ := filepath.Abs(opts.CasesDir)
		if sample.Heron.Scaffold == "user" {
			fixture := sample.Heron.Fixture
			if fixture == "" {
				fixture = "empty"
			}
			if fixture == "workspace" {
				if err := copyUserWorkspace(opts.Workspace, runWorkspace); err != nil {
					reasons = append(reasons, fmt.Sprintf("solver error: %v", err))
				}
			} else if err := os.MkdirAll(runWorkspace, 0o755); err != nil {
				reasons = append(reasons, fmt.Sprintf("solver error: %v", err))
			}
			if len(reasons) == 0 && sample.WorkspaceTemplate != "" {
				if err := copyTree(filepath.Join(casesRoot, sample.WorkspaceTemplate), runWorkspace, nil); err != nil {
					reasons = append(reasons, fmt.Sprintf("solver error: %v", err))
				}
			}
			if len(reasons) == 0 {
				reasons, flow = prepareUserWorkspace(runWorkspace, opts.Workspace, sample.Heron, opts.Arm)
			}
		} else {
			if err := copyTree(filepath.Join(casesRoot, sample.WorkspaceTemplate), runWorkspace, nil); err != nil {
				reasons = append(reasons, fmt.Sprintf("solver error: %v", err))
			}
			if len(reasons) == 0 {
				reasons, flow = prepareScaffoldWorkspace(runWorkspace, opts.ScaffoldsRoot, sample.Heron.Scaffold, opts.Arm, opts.Endpoint)
			}
		}
	}()
	result.InvalidReasons = append(result.InvalidReasons, reasons...)

	if len(result.InvalidReasons) == 0 {
		prompts := []string{sample.Input}
		if len(sample.Heron.Turns) > 0 {
			prompts = append([]string(nil), sample.Heron.Turns...)
		}
		response, timedOut, err := runTurn(
			opts.Executable,
			runWorkspace,
			prompts,
			opts.Timeout,
			flow,
			sample.Heron.WaitWakeup,
			filepath.Join(runDir, "stream.jsonl"),
			filepath.Join(runDir, "heron.stderr"),
		)
		if err != nil {
			result.InvalidReasons = append(result.InvalidReasons, fmt.Sprintf("solver error: %v", err))
		} else if timedOut {
			result.InvalidReasons = append(result.InvalidReasons, fmt.Sprintf("timeout after %gs", opts.Timeout.Seconds()))
		} else if response == nil {
			result.InvalidReasons = append(result.InvalidReasons, "no json-rpc response")
		} else if errObj, hasError := response["error"]; hasError && errObj != nil {
			message := ""
			if m, ok := errObj.(map[string]any); ok {
				message = asString(m["message"])
			}
			if message == "" {
				message = fmt.Sprintf("%v", errObj)
			}
			result.InvalidReasons = append(result.InvalidReasons, "json-rpc error: "+message)
		} else {
			payload := asMap(response["result"])
			sessionID := ""
			if payload != nil {
				sessionID = asString(payload["session_id"])
			}
			result.SessionID = sessionID
			sessionSrc := filepath.Join(runWorkspace, ".agents", "data", "sessions", sessionID)
			if sessionID != "" {
				if info, statErr := os.Stat(sessionSrc); statErr == nil && info.IsDir() {
					if err := copyTree(sessionSrc, filepath.Join(runDir, "session"), nil); err != nil {
						result.InvalidReasons = append(result.InvalidReasons, fmt.Sprintf("copy session: %v", err))
					}
				} else {
					result.InvalidReasons = append(result.InvalidReasons, fmt.Sprintf("session log not found for %s", sessionID))
				}
			} else {
				result.InvalidReasons = append(result.InvalidReasons, "session log not found for <empty>")
			}
		}

		if len(result.InvalidReasons) == 0 {
			obs, err := observeSession(filepath.Join(runDir, "session"))
			if err != nil {
				result.InvalidReasons = append(result.InvalidReasons, fmt.Sprintf("solver error: %v", err))
			} else {
				_ = writeJSON(filepath.Join(runDir, "observation.json"), obs.summary())
				checkResults := Evaluate(sample.Checks, obs, runWorkspace, opts.VerifyTimeout)
				quality, allPassed := summarize(checkResults)
				result.Checks = checkResults
				result.Quality = quality
				result.Passed = allPassed
				result.ExecutionValid = true
				result.Tokens = obs.Usage
				result.ModelRounds = len(obs.ModelResponses)
				result.ToolCalls = len(obs.ToolCalls)
				result.TopLevelToolCalls = len(obs.topLevelCalls())
				result.ScriptSteps = len(obs.scriptSteps())
				promptTokens := int(asIntFloat(obs.Usage["prompt_tokens"]))
				rounds := len(obs.ModelResponses)
				if rounds < 1 {
					rounds = 1
				}
				result.PromptTokensPerRound = math.Round(float64(promptTokens)/float64(rounds)*10) / 10
				hit := asIntFloat(obs.Usage["prompt_cache_hit_tokens"])
				if hit == 0 {
					hit = asIntFloat(obs.Usage["cache_read_input_tokens"])
				}
				result.CacheHitTokens = int(hit)
				result.StopReason = obs.StopReason
			}
		}
	}

	if _, err := os.Stat(filepath.Join(runDir, "session")); err != nil {
		copyLatestSession(runWorkspace, filepath.Join(runDir, "session"))
	}
	return finishSample(result, runDir, runWorkspace, sample, opts, started)
}

func finishSample(result Result, runDir, runWorkspace string, sample Case, opts RunOptions, started time.Time) Result {
	result.DurationMS = int(time.Since(started).Milliseconds())
	result.RunDir = runDir
	_ = writeJSON(filepath.Join(runDir, "result.json"), result)
	meta := map[string]any{
		"sample_id":          sample.ID,
		"arm":                opts.Arm,
		"model":              opts.Model,
		"epoch":              result.Epoch,
		"run_id":             result.RunID,
		"scaffold":           sample.Heron.Scaffold,
		"target":             result.Target,
		"fixture":            result.Fixture,
		"timeout":            opts.Timeout.Seconds(),
		"workspace_template": sample.WorkspaceTemplate,
		"heron_bin":          opts.Executable,
		"heron_version":      opts.Version,
		"heron_commit":       opts.CodeCommit,
		"heron_dirty":        opts.CodeDirty,
		"cases_hash":         opts.CasesHash,
		"config_path":        opts.ConfigPath,
	}
	_ = writeJSON(filepath.Join(runDir, "meta.json"), meta)
	return result
}

func copyLatestSession(workspaceDir, target string) {
	if _, err := os.Stat(target); err == nil {
		return
	}
	sessionsRoot := filepath.Join(workspaceDir, ".agents", "data", "sessions")
	entries, err := os.ReadDir(sessionsRoot)
	if err != nil {
		return
	}
	var latest string
	var latestTime time.Time
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		if latest == "" || info.ModTime().After(latestTime) {
			latest = filepath.Join(sessionsRoot, entry.Name())
			latestTime = info.ModTime()
		}
	}
	if latest == "" {
		return
	}
	_ = copyTree(latest, target, nil)
}

// runTurn spawns `heron --json-rpc` in the workspace and drives its turn loop.
func runTurn(executable, workspaceDir string, prompts []string, timeout time.Duration, flow string, waitWakeup bool, streamPath, stderrPath string) (map[string]any, bool, error) {
	if executable == "" {
		return nil, false, fmt.Errorf("eval executable is not set")
	}
	command := exec.Command(executable, "--json-rpc", "--flow", flow)
	command.Dir = workspaceDir
	workspace.SetProcessGroup(command)
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, false, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = stderrFile.Close() }()
	command.Stderr = stderrFile
	streamFile, err := os.Create(streamPath)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = streamFile.Close() }()

	if err := command.Start(); err != nil {
		return nil, false, err
	}
	lines := make(chan string, 64)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()

	writeTurn := func(id int, sessionID, prompt string) error {
		payload := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "turn",
			"params": map[string]any{
				"session_id":   sessionID,
				"input":        prompt,
				"follow_async": true,
			},
		}
		data, _ := json.Marshal(payload)
		data = append(data, '\n')
		_, writeErr := stdin.Write(data)
		return writeErr
	}

	_ = writeTurn(1, "", prompts[0])
	deadline := time.Now().Add(timeout)
	var response map[string]any
	timedOut := false
	currentID := 1
	promptIndex := 0
	sessionID := ""
	awaitingAsync := false
	initialTurn := ""
	turnCompleted := false
	wakeupSeen := false

loop:
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			timedOut = true
			break
		}
		var line string
		select {
		case next, ok := <-lines:
			if !ok {
				break loop
			}
			line = next
		case <-time.After(remaining):
			timedOut = true
			break loop
		}
		_, _ = streamFile.WriteString(line + "\n")
		_ = streamFile.Sync()
		var message map[string]any
		if json.Unmarshal([]byte(line), &message) != nil {
			continue
		}
		if id, ok := message["id"].(float64); ok && int(id) == currentID && (message["result"] != nil || message["error"] != nil) {
			response = message
			resultMap := asMap(message["result"])
			if resultMap != nil && asString(resultMap["session_id"]) != "" {
				sessionID = asString(resultMap["session_id"])
			}
			if message["error"] != nil {
				turnCompleted = true
			} else if resultMap != nil && isTruthy(resultMap["intermediate"]) {
				awaitingAsync = true
				initialTurn = asString(resultMap["flow_turn_id"])
				continue
			} else {
				turnCompleted = true
			}
		} else if awaitingAsync && asString(message["method"]) == "progress" {
			params := asMap(message["params"])
			if params != nil && asString(params["type"]) == "status" &&
				asString(params["flow_turn_id"]) != initialTurn && !isTruthy(params["intermediate"]) {
				turnCompleted = true
				if waitWakeup && asString(params["origin"]) == "wakeup" {
					wakeupSeen = true
				}
			}
		} else if waitWakeup && asString(message["method"]) == "progress" {
			params := asMap(message["params"])
			if params != nil && asString(params["type"]) == "status" && asString(params["origin"]) == "wakeup" {
				wakeupSeen = true
				turnCompleted = true
			}
		}
		if turnCompleted {
			if waitWakeup && !wakeupSeen && promptIndex+1 >= len(prompts) {
				outcome := waitForWakeup(workspaceDir, sessionID, deadline)
				if outcome == "fired" {
					wakeupSeen = true
				} else {
					break loop
				}
			}
			if promptIndex+1 < len(prompts) {
				promptIndex++
				currentID++
				if err := writeTurn(currentID, sessionID, prompts[promptIndex]); err != nil {
					break loop
				}
				awaitingAsync = false
				turnCompleted = false
				initialTurn = ""
				continue
			}
			break
		}
	}

	_ = stdin.Close()
	stopProcess(command)
	return response, timedOut, nil
}

func isTruthy(value any) bool {
	if value == nil {
		return false
	}
	if flag, ok := value.(bool); ok {
		return flag
	}
	return false
}

func stopProcess(command *exec.Cmd) {
	done := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(done)
	}()
	select {
	case <-done:
		return
	case <-time.After(300 * time.Millisecond):
	}
	if command.Process != nil {
		_ = command.Process.Signal(os.Interrupt)
	}
	select {
	case <-done:
		return
	case <-time.After(5 * time.Second):
	}
	_ = workspace.KillProcessGroup(command)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func waitForWakeup(workspaceDir, sessionID string, deadline time.Time) string {
	path := filepath.Join(workspaceDir, ".agents", "data", "sessions", sessionID, "flow.jsonl")
	seenCreated := false
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		text := string(raw)
		if err != nil {
			text = ""
		}
		if !seenCreated {
			if strings.Contains(text, "session.wakeup.created") {
				seenCreated = true
			} else {
				return "none"
			}
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var event map[string]any
			if json.Unmarshal([]byte(line), &event) != nil {
				continue
			}
			if asString(event["type"]) != "session.turn.ended" {
				continue
			}
			payload := asMap(event["payload"])
			if payload == nil {
				payload = map[string]any{}
			}
			origin := ""
			if turn := asMap(payload["turn"]); turn != nil {
				origin = asString(turn["origin"])
			}
			if origin == "" {
				origin = asString(payload["origin"])
			}
			if origin == "wakeup" {
				time.Sleep(200 * time.Millisecond)
				return "fired"
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return "timeout"
}
