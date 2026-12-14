package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withSam points ORCHAT_SAM at plan9port's sam so runEdit can run on the host.
func withSam(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/usr/lib/plan9/bin/sam"); err == nil {
		t.Setenv("ORCHAT_SAM", "/usr/lib/plan9/bin/sam")
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func editCall(file, old, new string, all bool) toolCall {
	var tc toolCall
	tc.Function.Name = "edit"
	tc.Function.Arguments = `{"file":` + jsonStr(file) + `,"old":` + jsonStr(old) + `,"new":` + jsonStr(new) + `,"all":` + boolStr(all) + `}`
	return tc
}

func jsonStr(s string) string {
	// minimal JSON string escaper for the test inputs
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestEditSimpleReplace(t *testing.T) {
	withSam(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "x.go")
	write(t, f, "package main\n\nconst maxToolRounds = 64\n\nfunc main() {}\n")

	got := runEdit(editCall(f, "const maxToolRounds = 64", "const maxToolRounds = 32", false))
	if !strings.HasPrefix(got.result, "ok:") {
		t.Fatalf("expected ok, got: %s", got.result)
	}
	body, _ := os.ReadFile(f)
	if !strings.Contains(string(body), "maxToolRounds = 32") {
		t.Fatalf("edit not applied: %s", body)
	}
}

func TestEditGoFootguns(t *testing.T) {
	withSam(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "x.go")
	write(t, f, "package main\n\nfunc main() {\n\tprint(\"old\")\n}\n")

	old := "\tprint(\"old\")"
	new := "\tprint(\"new\", 42) /* 2>&1 a/b & \\ */"
	got := runEdit(editCall(f, old, new, false))
	if !strings.HasPrefix(got.result, "ok:") {
		t.Fatalf("expected ok, got: %s", got.result)
	}
	body, _ := os.ReadFile(f)
	if !strings.Contains(string(body), new) {
		t.Fatalf("footgun text mangled:\n%s", body)
	}
}

func TestEditNotFoundNoWrite(t *testing.T) {
	withSam(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "x.go")
	orig := "package main\n"
	write(t, f, orig)
	got := runEdit(editCall(f, "NOT THERE", "x", false))
	if !strings.HasPrefix(got.result, "error:") {
		t.Fatalf("expected error, got: %s", got.result)
	}
	body, _ := os.ReadFile(f)
	if string(body) != orig {
		t.Fatalf("file changed on a failed match: %q", body)
	}
}

func TestEditAmbiguousRefused(t *testing.T) {
	withSam(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "x.go")
	orig := "a\nb\na\n"
	write(t, f, orig)
	got := runEdit(editCall(f, "a", "Z", false))
	if !strings.HasPrefix(got.result, "error:") || !strings.Contains(got.result, "matches 2 times") {
		t.Fatalf("expected ambiguity error, got: %s", got.result)
	}
	body, _ := os.ReadFile(f)
	if string(body) != orig {
		t.Fatalf("file changed on ambiguous match: %q", body)
	}
}

func TestEditAll(t *testing.T) {
	withSam(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "x.go")
	write(t, f, "a\nb\na\n")
	got := runEdit(editCall(f, "a", "Z", true))
	if !strings.HasPrefix(got.result, "ok:") {
		t.Fatalf("expected ok, got: %s", got.result)
	}
	body, _ := os.ReadFile(f)
	if string(body) != "Z\nb\nZ\n" {
		t.Fatalf("all replace wrong: %q", body)
	}
}

func TestEditDeletion(t *testing.T) {
	withSam(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "x.go")
	write(t, f, "keep\nDELETE ME\nkeep2\n")
	got := runEdit(editCall(f, "DELETE ME\n", "", false))
	if !strings.HasPrefix(got.result, "ok:") {
		t.Fatalf("expected ok, got: %s", got.result)
	}
	body, _ := os.ReadFile(f)
	if string(body) != "keep\nkeep2\n" {
		t.Fatalf("delete wrong: %q", body)
	}
}

func TestEditRunesBeforeTarget(t *testing.T) {
	withSam(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "x.txt")
	// multibyte runes before the target force rune-aware addressing
	write(t, f, "⑨ αβ «target»\n")
	got := runEdit(editCall(f, "target", "REPLACED", false))
	if !strings.HasPrefix(got.result, "ok:") {
		t.Fatalf("expected ok, got: %s", got.result)
	}
	body, _ := os.ReadFile(f)
	if string(body) != "⑨ αβ «REPLACED»\n" {
		t.Fatalf("rune handling wrong: %q", body)
	}
}

func TestEditEmptyOldRefused(t *testing.T) {
	withSam(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "x.go")
	write(t, f, "x\n")
	got := runEdit(editCall(f, "", "y", false))
	if !strings.HasPrefix(got.result, "error:") {
		t.Fatalf("expected refusal, got: %s", got.result)
	}
}
