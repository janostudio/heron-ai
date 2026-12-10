package types

import (
	"testing"
)

// The REPL recipe for a read-only-aggregation Agent: reads go through a program,
// writes stay direct so their approval is not taken mid-program. The two lists are
// complementary by construction (builtin − direct is what the program owns), and
// this test exists so the documented shape cannot drift from that rule.
func TestREPLSurfaceSplitsReadsIntoProgram(t *testing.T) {
	tools := ToolConfig{
		Builtin: []string{"REPL", "Config", "Record", "Logs", "Read", "Grep", "Glob", "Bash", "Define", "Write", "ScheduleWakeup"},
		Direct:  []string{"REPL", "Define", "Write", "ScheduleWakeup"},
	}

	direct := tools.InjectedBuiltin()
	if len(direct) != 4 {
		t.Fatalf("InjectedBuiltin = %v, want exactly the direct list", direct)
	}
	for _, name := range direct {
		if name == "Read" || name == "Bash" || name == "Record" {
			t.Fatalf("%q must not be injected directly when it belongs to the program", name)
		}
	}

	sandbox := tools.SandboxBuiltin()
	want := map[string]bool{"Config": true, "Record": true, "Logs": true, "Read": true, "Grep": true, "Glob": true, "Bash": true}
	if len(sandbox) != len(want) {
		t.Fatalf("SandboxBuiltin = %v, want %d read-only tools", sandbox, len(want))
	}
	for _, name := range sandbox {
		if !want[name] {
			t.Fatalf("%q is not part of the read-only program surface", name)
		}
	}

	// A tool lives in exactly one place: the write surface must not also be
	// callable from inside a program, or approval could be requested mid-run.
	for _, name := range sandbox {
		if name == "Define" || name == "Write" {
			t.Fatalf("%q must stay direct: its approval cannot be answered mid-program", name)
		}
	}
}

// Declaring REPL without a direct list moves every code tool into the program,
// which is why the documented recipe sets Direct explicitly.
func TestREPLWithoutDirectMovesCodeToolsIntoProgram(t *testing.T) {
	tools := ToolConfig{Builtin: []string{"REPL", "Read", "Bash", "Define"}}

	if got := tools.InjectedBuiltin(); len(got) != 2 || got[0] != "REPL" || got[1] != "Define" {
		t.Fatalf("InjectedBuiltin = %v, want [REPL Define]", got)
	}
	if got := tools.SandboxBuiltin(); len(got) != 5 {
		t.Fatalf("SandboxBuiltin = %v, want the five code tools", got)
	}
}
