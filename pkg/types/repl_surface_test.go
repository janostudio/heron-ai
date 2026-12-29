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

// Without tools.direct the default hybrid surface applies: every effective
// builtin is injected directly and the same scriptable tools sit in the REPL
// catalog, so a legacy definition that declared REPL without listing the code
// tools keeps them in both places.
func TestREPLWithoutDirectUsesHybridSurface(t *testing.T) {
	tools := ToolConfig{Builtin: []string{"REPL", "Read", "Bash", "Define"}}

	injected := tools.InjectedBuiltin()
	wantInjected := map[string]bool{"REPL": true, "Read": true, "Bash": true, "Write": true, "Grep": true, "Glob": true, "Define": true}
	if len(injected) != len(wantInjected) {
		t.Fatalf("InjectedBuiltin = %v, want %v", injected, wantInjected)
	}
	for _, name := range injected {
		if !wantInjected[name] {
			t.Fatalf("unexpected injected tool %q", name)
		}
	}
	if got := tools.SandboxBuiltin(); len(got) != 5 {
		t.Fatalf("SandboxBuiltin = %v, want the five code tools", got)
	}
}
