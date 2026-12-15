package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// These tests exercise the tools against the REAL translator/dispatcher when a
// sibling plan9iso checkout builds them, and skip cleanly otherwise.  The stub
// tests pin orchat's contract with the boundary; these pin the boundary itself,
// so a wire-format drift (a renamed dispatch field, a changed refusal prefix)
// is caught where it is cheap.
//
//	ORCHAT_TRANSLATE=/path/to/posixrc
//	ORCHAT_RUNBOOK=/path/to/runbook   RUNBOOKS=/path/to/runbooks

// realTranslate finds a posixrc binary (env, then $PATH) or skips.
func realTranslate(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("ORCHAT_TRANSLATE"); p != "" {
		return p
	}
	if p, err := exec.LookPath("posixrc"); err == nil {
		return p
	}
	t.Skip("no posixrc: set $ORCHAT_TRANSLATE or put posixrc on $path")
	return ""
}

func TestIntegrationTranslateSuccess(t *testing.T) {
	t.Setenv("ORCHAT_TRANSLATE", realTranslate(t))
	got := runTranslate(translateCall("ls -l 2>&1 | grep foo > out.txt"))
	if got.result != "ls -l >[2=1] | grep foo >out.txt" {
		t.Fatalf("real translate = %q", got.result)
	}
}

func TestIntegrationTranslateRefusal(t *testing.T) {
	t.Setenv("ORCHAT_TRANSLATE", realTranslate(t))
	got := runTranslate(translateCall("for i in a b; do echo $i; done"))
	if !strings.HasPrefix(got.result, "refused:") || !strings.Contains(got.result, "for") {
		t.Fatalf("real refusal = %q", got.result)
	}
}

// TestIntegrationRunbookCovered needs both a dispatcher and a runbooks/ tree.
func TestIntegrationRunbookCovered(t *testing.T) {
	if os.Getenv("RUNBOOKS") == "" {
		t.Skip("set $RUNBOOKS to a runbooks/ tree")
	}
	bin := os.Getenv("ORCHAT_RUNBOOK")
	if bin == "" {
		if p, err := exec.LookPath("runbook"); err == nil {
			bin = p
		}
	}
	if bin == "" {
		t.Skip("no runbook dispatcher: set $ORCHAT_RUNBOOK or put runbook on $path")
	}
	t.Setenv("ORCHAT_RUNBOOK", bin)
	got := runRunbook(runbookCall("process_observe", "plan9"))
	if !strings.Contains(got.result, "oracle=") || !strings.Contains(got.result, "verbatim") {
		t.Fatalf("real dispatch result = %q", got.result)
	}
	if !strings.Contains(got.result, "/proc/") {
		t.Fatalf("plan body not included:\n%s", got.result)
	}
}

func TestIntegrationRunbookMissing(t *testing.T) {
	if os.Getenv("RUNBOOKS") == "" {
		t.Skip("set $RUNBOOKS to a runbooks/ tree")
	}
	bin := os.Getenv("ORCHAT_RUNBOOK")
	if bin == "" {
		if p, err := exec.LookPath("runbook"); err == nil {
			bin = p
		}
	}
	if bin == "" {
		t.Skip("no runbook dispatcher")
	}
	t.Setenv("ORCHAT_RUNBOOK", bin)
	got := runRunbook(runbookCall("definitely_not_a_task", "plan9"))
	if !strings.Contains(got.result, "D0:") {
		t.Fatalf("expected a D0 coverage refusal, got: %q", got.result)
	}
}
