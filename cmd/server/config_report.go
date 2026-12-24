package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/metrics"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func printBuiltinSkillWarnings(defs *types.Definitions) {
	missing := config.BuiltinAgentsMissingSkills(defs)
	names := make([]string, 0, len(missing))
	for name := range missing {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Printf("warning: builtin agent %q declares skill(s) %s that this workspace does not provide; install them under .agents/skills (a symlink is fine)\n",
			name, strings.Join(missing[name], ", "))
	}
}

func checkConfigOnly(flowPath string) int {
	loader := config.NewConfigLoader(".")
	defs, err := loader.LoadDefinitions(context.Background(), config.DefinitionsLoadRequest{
		FlowPath: resolveFlowPath(flowPath),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "config invalid: %v\n", err)
		return 1
	}
	names := make([]string, 0, len(defs.Flow.Teams))
	for name := range defs.Flow.Teams {
		names = append(names, name)
	}
	sort.Strings(names)
	isolated := 0
	for _, name := range names {
		binding := defs.Flow.Teams[name]
		lifecycle := binding.EffectiveLifecycle()
		if lifecycle.IsIsolated() {
			isolated++
		}
		origin := ""
		if binding.Builtin {
			// Say where a binding came from: a Team nobody declared in this
			// workspace would otherwise look like a typo in the flow file.
			origin = "  (builtin)"
		}
		fmt.Printf("%-12s team=%-12s lifecycle=%s%s\n", name, binding.TeamID, lifecycle, origin)
	}
	fmt.Printf("flow %s: %d bindings ok (%d isolated)\n", defs.Flow.ID, len(names), isolated)
	printConditionalRules(defs)
	printAgentOverrides()
	printToolSurfaceWarnings(defs)
	printPrivateKnowledgeBashWarnings(defs)
	printBuiltinSkillWarnings(defs)
	printUnknownSettingsWarnings()
	printDispatchRecordWarnings(defs)
	printEventSubscriptions(defs)
	printCronSpecs(defs)
	// The permission posture is validated here: this mode exists to refuse a
	// deployment that would behave differently than its author thinks, and a
	// misspelled decision silently falling back to allow is exactly that.
	if problems := loader.LoadPermissions().Validate(); len(problems) > 0 {
		for _, problem := range problems {
			fmt.Fprintf(os.Stderr, "config invalid: %s\n", problem)
		}
		return 1
	}
	return modelPoolCheck()
}

// printImageTool reports whether the Image tool will be registered.
//
// It is a one-line answer to "why can't the model generate images": the section
// can be on while the catalog offered no image model, and that difference is
// otherwise only visible as an absent tool.
func printImageTool(image types.ImageToolConfig, capabilities []types.CapabilityModel) {
	if !image.Enabled {
		return
	}
	chosen := ""
	for _, capability := range capabilities {
		if capability.Type != "image" || capability.BaseURL == "" {
			continue
		}
		if image.Model == "" || capability.Name == image.Model {
			chosen = capability.Name
			break
		}
	}
	if chosen == "" {
		fmt.Printf("image tool: disabled (tools.image is on but the catalog listed no image model)\n")
		return
	}
	fmt.Printf("image tool: enabled (model %s)\n", chosen)
}

// printJudgeTool reports whether the Judge tool will be registered.
func printJudgeTool(judge types.JudgeToolConfig, capabilities []types.CapabilityModel) {
	if !judge.Enabled {
		return
	}
	chosen := ""
	for _, capability := range capabilities {
		if capability.Type != "decision" || capability.BaseURL == "" {
			continue
		}
		if judge.Model == "" || capability.Name == judge.Model {
			chosen = capability.Name
			break
		}
	}
	if chosen == "" {
		fmt.Printf("judge tool: disabled (tools.judge is on but the catalog listed no decision model)\n")
		return
	}
	fmt.Printf("judge tool: enabled (model %s)\n", chosen)
}

// printSpeechTool reports whether the Speech tool will be registered.
func printSpeechTool(speech types.SpeechToolConfig) {
	if !speech.Enabled {
		return
	}
	if strings.TrimSpace(speech.BaseURL) == "" {
		fmt.Printf("speech tool: disabled (tools.speech is on but base_url is empty)\n")
		return
	}
	if strings.TrimSpace(speech.Model) == "" {
		fmt.Printf("speech tool: disabled (tools.speech is on but model is empty)\n")
		return
	}
	fmt.Printf("speech tool: enabled (provider %s, model %s, voice %s)\n",
		speech.Provider, speech.Model, speech.Voice)
	// Two fields have no counterpart in the other shape. Silently dropping them
	// is how "I set a speed and nothing changed" becomes a bug report.
	if speech.Provider == "elevenlabs" && (speech.Speed > 0 || strings.TrimSpace(speech.Instructions) != "") {
		fmt.Printf("speech tool: note - speed/instructions have no elevenlabs equivalent and are ignored\n")
	}
}

// printAgentOverrides reports the settings.json agent overrides in effect.
//
// An override wins over the AGENT.md without editing it, which is the point —
// and also the reason it has to be printed: otherwise "why is this agent
// running that model" has no answer short of diffing settings against every
// definition on disk.
func printAgentOverrides() {
	overrides, err := config.NewConfigLoader(".").LoadAgentOverrides()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		return
	}
	if len(overrides) == 0 {
		return
	}
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		sections := make([]string, 0, 4)
		var patch map[string]any
		if err := json.Unmarshal(overrides[name], &patch); err == nil {
			for key := range patch {
				sections = append(sections, key)
			}
			sort.Strings(sections)
		}
		fmt.Printf("agent %-16s overridden by settings.json agents.%s (%s)\n",
			name, name, strings.Join(sections, ", "))
	}
}

// modelPoolCheck reports what .agents/models.json resolves to, including the
// catalogs discovery fetched or served from cache.
//
// It resolves models without building a provider: --check-config answers "is
// this configuration valid", and constructing a provider would also pin the
// HTTP and streaming decisions that belong to a real run.
//
// A project without models.json is warned about rather than rejected — this mode
// has always validated orchestration definitions, and a registry is not a
// prerequisite for checking them. A models.json that exists but does not resolve
// is an error: that is the case a person runs this command to catch.
func modelPoolCheck() int {
	if _, err := os.Stat(filepath.Join(".agents", "models.json")); err != nil {
		fmt.Fprintln(os.Stderr, "warning: .agents/models.json not found; model pool not checked")
		return 0
	}
	models, reports, err := resolveModels(context.Background(), "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "config invalid: %v\n", err)
		return 1
	}
	defaultName := models.Model
	if profile, err := resolveModelProfile(models); err == nil {
		defaultName = profile.Name
	}
	checkLoader := config.NewConfigLoader(".")
	printImageTool(checkLoader.LoadImageToolSettings(), models.Capabilities)
	printJudgeTool(checkLoader.LoadJudgeToolSettings(), models.Capabilities)
	printSpeechTool(checkLoader.LoadSpeechToolSettings())

	discoveryUsed := false
	for _, report := range reports {
		fmt.Printf("%-12s models: %s\n", report.Provider, report.Summary())
		if report.Source != "disabled" {
			discoveryUsed = true
		}
	}
	source := "static"
	if discoveryUsed {
		source = "static+discovery"
	}
	fmt.Printf("model pool: %d profiles (%s), default %s\n", len(models.Models), source, defaultName)
	return 0
}

// printUnknownSettingsWarnings reports keys in .agents/settings.json that no
// loader reads.
//
// A misspelled key is silent at runtime — each loader decodes its own section
// and ignores the rest — so the file looks applied while part of it does
// nothing. Printing here as well as through the logger is deliberate:
// --check-config is the command a person runs *to* validate configuration, and
// it never builds a logger.
func printUnknownSettingsWarnings() {
	for _, unknown := range config.NewConfigLoader(".").UnknownSettingsFields() {
		fmt.Fprintf(os.Stderr, "warning: .agents/settings.json: %s\n", unknown)
	}
}

// handleMetrics serves the process counters in Prometheus text exposition
// format.
//
// The counters are a handful of integers, so the exposition is written here
// rather than through a client library: one format string instead of a
// dependency, and a scraper either parses it or the bug is in this function.
func handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = io.WriteString(w, metrics.Render())
}

// printConditionalRules lists the rules that are not in the system prompt, and
// reports the path patterns that can never match.
//
// A conditional rule is invisible by design: it is absent from the prompt on
// every turn that does not touch its directory. That is the point, and it is
// also why it needs printing — "why did this rule never apply" has no answer
// anywhere else. The lint half matters as much: an absolute pattern or a ".."
// silently never matches.
func printConditionalRules(defs *types.Definitions) {
	if defs == nil {
		return
	}
	names := make([]string, 0, len(defs.Rules))
	for name := range defs.Rules {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rule := defs.Rules[name]
		if len(rule.Paths) == 0 {
			continue
		}
		fmt.Fprintf(os.Stderr, "info: rule %q is conditional: paths=%v\n", rule.ID, rule.Paths)
		if warning := config.RulePathConfigWarning(rule); warning != "" {
			fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
		}
	}
}

// printToolSurfaceWarnings reports tool declarations the derived surface makes
// redundant, so a definition that looks like it injects Bash does not silently mean
// something else. Warnings, not errors: the runtime resolves them the same way.
func printToolSurfaceWarnings(defs *types.Definitions) {
	if defs == nil {
		return
	}
	names := make([]string, 0, len(defs.Agents))
	for name := range defs.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, warning := range config.ToolSurfaceWarnings(defs.Agents[name]) {
			fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
		}
	}
	for _, warning := range config.REPLDisabledWarnings(defs) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	for _, warning := range config.HITLScriptWarnings(defs) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
}

// printDispatchRecordWarnings names dispatch edges whose command call can only
// resolve the caller's own output record after that caller's turn ends. The
// dispatch waits for that boundary, so the wait is expected behaviour rather
// than a stall.
func printDispatchRecordWarnings(defs *types.Definitions) {
	if defs == nil {
		return
	}
	for _, warning := range config.DispatchRecordWarnings(defs.Flow, defs.Teams) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
}

// printEventSubscriptions names the event subscriptions a Flow declares, so
// --check-config shows what an external event can start.
func printEventSubscriptions(defs *types.Definitions) {
	if defs == nil || len(defs.Flow.Events) == 0 {
		return
	}
	for _, sub := range defs.Flow.Events {
		fmt.Printf("event %-20s team=%-12s on=%s/%s\n", sub.ID, sub.Team, sub.On.Source, sub.On.Type)
	}
}

// printCronSpecs names each scheduled turn and when it will next fire, so
// --check-config answers "did the expression parse and when does it run"
// without waiting for a timer.
func printCronSpecs(defs *types.Definitions) {
	if defs == nil || len(defs.Crons) == 0 {
		return
	}
	now := time.Now()
	for _, spec := range defs.Crons {
		next := "never"
		if at, ok := spec.NextFire(now); ok {
			next = at.UTC().Format(time.RFC3339)
		}
		tz := spec.Timezone
		if strings.TrimSpace(tz) == "" {
			tz = "local"
		}
		team := spec.Team
		if strings.TrimSpace(team) == "" {
			team = defs.Flow.EntryTeamID
		}
		state := "enabled"
		if !spec.IsEnabled() {
			state = "disabled"
		}
		fmt.Printf("cron %-20s expr=%q tz=%s team=%s %s next=%s\n", spec.ID, spec.Expr, tz, team, state, next)
	}
}

// printPrivateKnowledgeBashWarnings reports Agents whose private knowledge tree
// makes the tool gate withhold Bash at run time.
//
// The tree is read here because the definition alone cannot answer it: a
// directory that is missing, empty, or holds only index.md protects nothing and
// costs the Agent no tool. An unreadable tree is reported separately rather than
// skipped — the gate treats it as private and withholds Bash, so staying quiet
// would call the definition fine and let it fail on its first shell call.
func printPrivateKnowledgeBashWarnings(defs *types.Definitions) {
	if defs == nil {
		return
	}
	files := storage.NewFileStore(".")
	ctx := context.Background()
	hasPrivate := make(map[string]bool, len(defs.Agents))
	for name := range defs.Agents {
		has, err := knowledge.HasPrivateEntries(ctx, files, name)
		if err != nil {
			fmt.Fprintf(os.Stderr,
				"warning: agent %q: private knowledge tree could not be read (%v); Bash is withheld at run time rather than granted unread\n",
				name, err)
			continue
		}
		if has {
			hasPrivate[name] = true
		}
	}
	for _, warning := range config.PrivateKnowledgeBashWarnings(defs, hasPrivate) {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
}

func applyMaxRounds(limits *types.RuntimeLimits, maxRounds int) {
	if limits == nil || maxRounds <= 0 {
		return
	}
	limits.MaxAgentRounds = maxRounds
}

// buildProvider loads flow definitions and constructs the model provider
// router. It is shared by the interactive/HTTP runtimes and the summary CLI so
// provider construction stays in one place. modelOverride, when non-empty,
// replaces the default model selected by models.json's "model" field.
//
// The startup loader stays cwd-relative on purpose. Its base also feeds the
// legacy settings reads (models.json, settings.json, logging) that have always
// resolved against the process cwd, so switching it to an absolute base would
// silently change which files the engine starts from. The reload path, built
// separately in BuildRuntime, is the one that needs an absolute root.
// buildProvider builds the definition tree and the model router.
//
// capture, when given, receives the resolved model configuration including the
// catalog snapshots. It is an out-parameter rather than a fourth return value
// because every other caller (single-prompt runs, --check-config, tests) has no
// use for it and would only carry a blank identifier for it.
