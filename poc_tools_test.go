package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// stub writes an executable shell stub and returns its path.  Tests never shell
// out to the real translator/dispatcher; they pin the CONTRACT orchat has with
// them (argv, stdout/stderr split, exit codes), so the tests stay hermetic.
func stub(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub tests need a POSIX shell")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "stub")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0755); err != nil {
		t.Fatal(err)
	}
	return p
}

func translateCall(bash string) toolCall {
	var tc toolCall
	tc.Function.Name = "translate"
	tc.Function.Arguments = `{"bash":` + jsonStr(bash) + `}`
	return tc
}

func runbookCall(task, os string) toolCall {
	var tc toolCall
	tc.Function.Name = "runbook"
	tc.Function.Arguments = `{"task":` + jsonStr(task) + `,"os":` + jsonStr(os) + `}`
	return tc
}

func TestTranslateSuccess(t *testing.T) {
	s := stub(t, "echo 'ls >[2=1] | grep foo >out.txt'\n")
	t.Setenv("ORCHAT_TRANSLATE", s)
	got := runTranslate(translateCall("ls -l 2>&1 | grep foo > out.txt"))
	if got.result != "ls >[2=1] | grep foo >out.txt" {
		t.Fatalf("translate result = %q", got.result)
	}
	if !strings.Contains(got.trace, "2>&1") {
		t.Fatalf("trace should echo the bash input: %q", got.trace)
	}
}

func TestTranslateRefusal(t *testing.T) {
	// Exit 3 is the translator's refusal.  The model must see the verbatim
	// message, not an error wrapping it.
	s := stub(t, "echo 'refused: `for` is not supported (command-line scope) (for)' >&2\nexit 3\n")
	t.Setenv("ORCHAT_TRANSLATE", s)
	got := runTranslate(translateCall("for i in a b; do echo $i; done"))
	if !strings.HasPrefix(got.result, "refused:") {
		t.Fatalf("expected a refusal, got: %q", got.result)
	}
	if !strings.Contains(got.result, "`for` is not supported") {
		t.Fatalf("refusal text not passed through verbatim: %q", got.result)
	}
	if !strings.Contains(got.trace, "refused") {
		t.Fatalf("trace should mark the refusal: %q", got.trace)
	}
}

// On Plan 9, Go maps EVERY non-zero exit to 1 (syscall.Waitmsg.ExitStatus), so
// a refusal must be recognised by its stderr prefix, not the exit number.  This
// pins that: exit 1 with a refusal message is still a refusal.
func TestTranslateRefusalByPrefix(t *testing.T) {
	s := stub(t, "echo 'refused: `while`/`until` is not supported' >&2\nexit 1\n")
	t.Setenv("ORCHAT_TRANSLATE", s)
	got := runTranslate(translateCall("while x; do y; done"))
	if !strings.HasPrefix(got.result, "refused:") {
		t.Fatalf("prefix-based refusal not detected: %q", got.result)
	}
}

func TestTranslateParseError(t *testing.T) {
	s := stub(t, "echo 'syntax error near unexpected token' >&2\nexit 2\n")
	t.Setenv("ORCHAT_TRANSLATE", s)
	got := runTranslate(translateCall("ls |"))
	if !strings.HasPrefix(got.result, "error:") {
		t.Fatalf("a parse error should be an error, got: %q", got.result)
	}
}

func TestTranslateMissingBinary(t *testing.T) {
	t.Setenv("ORCHAT_TRANSLATE", filepath.Join(t.TempDir(), "no-such-posixrc"))
	got := runTranslate(translateCall("ls"))
	if !strings.HasPrefix(got.result, "error:") || !strings.Contains(got.result, "translator") {
		t.Fatalf("missing translator should be a clear error, got: %q", got.result)
	}
}

func TestTranslateEmptyRefused(t *testing.T) {
	got := runTranslate(translateCall("   "))
	if !strings.HasPrefix(got.result, "error:") {
		t.Fatalf("empty input should be rejected locally, got: %q", got.result)
	}
}

func TestRunbookDispatch(t *testing.T) {
	plan := "#!/bin/rc\nawk '{print $3; exit}' /proc/^$1^/status\n"
	dir := t.TempDir()
	binding := filepath.Join(dir, "plan9.sh")
	if err := os.WriteFile(binding, []byte(plan), 0644); err != nil {
		t.Fatal(err)
	}
	s := stub(t, "printf 'binding=%s\\noracle=goal\\ntask=process_observe\\n' "+strconv.Quote(binding)+"\n")
	t.Setenv("ORCHAT_RUNBOOK", s)
	got := runRunbook(runbookCall("process_observe", "plan9"))
	if !strings.Contains(got.result, plan) {
		t.Fatalf("plan not returned:\n%s", got.result)
	}
	if !strings.Contains(got.result, "oracle=goal") || !strings.Contains(got.result, "os=plan9") {
		t.Fatalf("header missing oracle/os: %q", got.result)
	}
	if !strings.Contains(got.result, "verbatim") {
		t.Fatalf("result should tell the model to run it verbatim: %q", got.result)
	}
}

func TestRunbookNoRunbook(t *testing.T) {
	// Exit 4 is D0's coverage refusal: honest, and distinct from a translation
	// refusal.  The model must see the covered set.
	s := stub(t, "echo 'D0: no runbook for task \"hostname\"' >&2\necho 'covered tasks: process_observe serve_page' >&2\nexit 4\n")
	t.Setenv("ORCHAT_RUNBOOK", s)
	got := runRunbook(runbookCall("hostname", "plan9"))
	if !strings.Contains(got.result, "D0:") {
		t.Fatalf("coverage refusal not passed through: %q", got.result)
	}
	if !strings.Contains(got.result, "covered tasks") {
		t.Fatalf("covered set missing: %q", got.result)
	}
	if !strings.Contains(got.trace, "no runbook") {
		t.Fatalf("trace should mark the miss: %q", got.trace)
	}
}

func TestRunbookMissingBinary(t *testing.T) {
	t.Setenv("ORCHAT_RUNBOOK", filepath.Join(t.TempDir(), "no-such-runbook"))
	got := runRunbook(runbookCall("process_observe", "plan9"))
	if !strings.HasPrefix(got.result, "error:") || !strings.Contains(got.result, "dispatcher") {
		t.Fatalf("missing dispatcher should be a clear error, got: %q", got.result)
	}
}

func TestRunbookBadOS(t *testing.T) {
	got := runRunbook(runbookCall("process_observe", "beos"))
	if !strings.HasPrefix(got.result, "error:") {
		t.Fatalf("bad os should be rejected locally, got: %q", got.result)
	}
}

// dispatchTool must route the new tools (and still reject an unknown one).
func TestDispatchToolRouting(t *testing.T) {
	s := stub(t, "echo 'ls'\n")
	t.Setenv("ORCHAT_TRANSLATE", s)
	if got := dispatchTool("", translateCall("ls")); got.result != "ls" {
		t.Fatalf("dispatchTool translate = %q", got.result)
	}
	if got := dispatchTool("", toolCall{}); !strings.Contains(got.result, "unknown tool") {
		t.Fatalf("dispatchTool unknown = %q", got.result)
	}
}

// The tool NAMES are the API the model sees; a rename must be deliberate.
func TestToolNames(t *testing.T) {
	fns := []struct {
		name string
		got  tool
	}{
		{"translate", translateTool()},
		{"runbook", runbookTool()},
	}
	for _, f := range fns {
		if f.got.Function.Name != f.name {
			t.Fatalf("tool name = %q, want %q", f.got.Function.Name, f.name)
		}
		if len(f.got.Function.Parameters) == 0 {
			t.Fatalf("%s has no parameters schema", f.name)
		}
	}
}
