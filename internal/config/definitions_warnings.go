package config

import (
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func checkToolVisibility(agent types.AgentConfig) error {
	direct := agent.Tools.Direct
	if len(direct) == 0 {
		return nil
	}
	declared := make(map[string]struct{}, len(agent.Tools.Builtin)+len(agent.Tools.Custom)+len(agent.Tools.MCP))
	for _, name := range agent.Tools.Builtin {
		declared[name] = struct{}{}
	}
	for _, name := range agent.Tools.Custom {
		declared[name] = struct{}{}
	}
	for _, name := range agent.Tools.MCP {
		declared[name] = struct{}{}
	}
	injectsREPL := false
	for _, name := range direct {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("agent %q: tools.direct contains an empty name", agent.Name)
		}
		if _, ok := declared[name]; !ok {
			return fmt.Errorf("agent %q: tools.direct lists %q, which tools.builtin/custom/mcp do not declare", agent.Name, name)
		}
		if name == replToolName {
			injectsREPL = true
		}
	}
	sandboxed := agent.Tools.SandboxBuiltin()
	if len(sandboxed) == 0 {
		return nil
	}
	if _, declaresREPL := declared[replToolName]; !declaresREPL {
		return fmt.Errorf(
			"agent %q: tools.direct leaves %d builtin tool(s) with no way to call them (%s is not declared at all)",
			agent.Name, len(sandboxed), replToolName)
	}
	if !injectsREPL {
		return fmt.Errorf(
			"agent %q: tools.direct leaves %d builtin tool(s) reachable only from inside %s, but does not inject %s itself (add %q to tools.direct)",
			agent.Name, len(sandboxed), replToolName, replToolName, replToolName)
	}
	return nil
}

// ToolSurfaceWarnings reports declarations the derived tool surface makes
// redundant or legacy. The default surface is hybrid — every builtin is direct
// and every scriptable builtin is also in the REPL catalog — so listing a code
// tool next to REPL is expected, not redundant. A definition that still sets
// tools.direct keeps the old complementary split and gets a deprecation note.
func ToolSurfaceWarnings(agent types.AgentConfig) []string {
	if len(agent.Tools.Direct) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(
		"agent %q sets tools.direct, which keeps the legacy split surface; leave it unset to use the default hybrid surface (builtins direct + REPL catalog)",
		agent.Name)}
}

// REPLDisabledWarnings is retained for callers that print configuration
// warnings. Under the hybrid surface disabling tools.repl only removes the REPL
// tool itself: every direct builtin stays callable, so no agent loses its code
// tools and there is nothing to warn about.
func REPLDisabledWarnings(defs *types.Definitions) []string {
	return nil
}

// HITLScriptWarnings reports Agents whose approval list names a write tool while
// they also run programs that can write through Bash.
//
// hitl.require matches the name of the tool a step calls, and nothing else. A
// program that writes a file with a shell command calls Bash — never Write — so
// requiring Write leaves that path unguarded, which is the one gap a reader is
// most likely to read as closed. Warnings, not errors: the declaration says what
// it asked for, and the posture is resolved the same way at run time.
func HITLScriptWarnings(defs *types.Definitions) []string {
	if defs == nil {
		return nil
	}
	names := make([]string, 0, len(defs.Agents))
	for name := range defs.Agents {
		names = append(names, name)
	}
	sort.Strings(names)

	var out []string
	for _, name := range names {
		agent := defs.Agents[name]
		if agent.HITL == nil || !agent.HITL.Enabled {
			continue
		}
		if !agent.Tools.DeclaresREPL() && !declaresBuiltin(agent, "Bash") {
			continue
		}
		for _, required := range agent.HITL.Require {
			if !isWriteTool(required) {
				continue
			}
			out = append(out, fmt.Sprintf(
				"agent %q requires approval on %s, but a step that writes through Bash calls Bash instead: that file lands without a prompt",
				name, required))
		}
	}
	return out
}

// isWriteTool names the tools whose only effect is a file write. A shell command
// is deliberately not one: requiring Bash would gate every read too.
func isWriteTool(name string) bool {
	switch name {
	case "Write", "Edit", "MultiEdit":
		return true
	default:
		return false
	}
}

func declaresBuiltin(agent types.AgentConfig, name string) bool {
	for _, tool := range agent.Tools.Builtin {
		if tool == name {
			return true
		}
	}
	return false
}

// loadBuiltinSkills reads the Skills compiled into the engine.
//
// They are parsed straight from the embedded tree. There is no workspace copy
// to install, edit, or keep in sync: Path is a virtual path (builtin.SkillScheme)
// that the file tools resolve against this same tree, so the text a reader sees
// is always the text of the binary that is running.
