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
// redundant, one line each: a code tool listed next to REPL. It is a warning rather
// than an error because the runtime resolves it the same way either way, and it is
// reported by --check-config rather than the logger because the person who can fix
// it is the one running the check.
func ToolSurfaceWarnings(agent types.AgentConfig) []string {
	if len(agent.Tools.Direct) > 0 || !agent.Tools.DeclaresREPL() {
		return nil
	}
	var out []string
	for _, name := range agent.Tools.Builtin {
		if types.IsREPLCodeTool(name) {
			out = append(out, fmt.Sprintf(
				"agent %q declares %s, which REPL already implies: it runs inside the program either way",
				agent.Name, name))
		}
	}
	return out
}

// REPLDisabledWarnings reports Agents that declare REPL while settings.json turns the
// tool off. The surface is derived from that declaration, so the Agent loses its code
// tools and gets nothing in their place — a configuration that runs but cannot work.
func REPLDisabledWarnings(defs *types.Definitions) []string {
	if defs == nil || defs.Script.Enabled {
		return nil
	}
	names := make([]string, 0, len(defs.Agents))
	for name := range defs.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []string
	for _, name := range names {
		if defs.Agents[name].Tools.DeclaresREPL() {
			out = append(out, fmt.Sprintf(
				"agent %q declares REPL but settings.json sets tools.repl.enabled false: its code tools are removed and nothing replaces them",
				name))
		}
	}
	return out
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

// PrivateKnowledgeBashWarnings reports Agents that will lose Bash at run time,
// one line each: they declare a shell and keep a private knowledge tree.
//
// The two are mutually exclusive by construction (internal/agent/bash_gate.go):
// Bash is `shell -c` and no path restriction can apply to an opaque program, so
// an Agent with knowledge to hide does not get it. Nothing in the definition
// says so, and the cost of finding out is a round that fails in the middle, so
// it is reported at load time. A warning rather than an error: removing the
// tree, moving the entries to the shared one, and dropping the shell are all
// legitimate answers, and the definition may never call Bash anyway.
//
// hasPrivate comes from the caller because answering it needs a file store:
// knowledge.HasPrivateEntries is the same oracle the run-time gate uses.
func PrivateKnowledgeBashWarnings(defs *types.Definitions, hasPrivate map[string]bool) []string {
	if defs == nil || len(hasPrivate) == 0 {
		return nil
	}
	names := make([]string, 0, len(defs.Agents))
	for name := range defs.Agents {
		names = append(names, name)
	}
	sort.Strings(names)

	var out []string
	for _, name := range names {
		if !hasPrivate[name] {
			continue
		}
		agent := defs.Agents[name]
		declared := ""
		switch {
		case agent.Tools.DeclaresREPL():
			declared = "REPL"
		case declaresBuiltin(agent, "Bash"):
			declared = "Bash"
		default:
			continue
		}
		out = append(out, fmt.Sprintf(
			"agent %q declares %s and has private knowledge (.agents/agents/%s/knowledge): "+
				"Bash is withheld at run time because a shell cannot be confined to the rest of the workspace, "+
				"so any step that shells out fails. Move those entries to .agents/knowledge, or drop %s",
			name, declared, name, declared))
	}
	return out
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
