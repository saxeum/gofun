# AGENTS.md

Guidance for automated agents working in this repository.

## Project

`gofun` is the first AI coding agent for Plan 9, written in Go. It is a
multi-turn chat client for the OpenRouter API that exposes four tools: `run_rc`
(execute `rc(1)` commands on the local 9front machine), `edit` (exact-string
file editing), `translate` (the cross-compiled posixrc bash->rc boundary), and
`runbook` (look up a curated native Plan 9 plan). `web_search` is a fifth when
a Brave key is present.

- Module: `github.com/saxeum/gofun` (see `go.mod`)
- Toolchain: go1.27.5 plan9/amd64
- Network: OpenRouter only, over https via webfs (there is no `curl`).

## Build and run

The canonical program is `orchat.go`, and it is the only `package main` file in
the directory.

	go build -o orchat orchat.go
	OPENROUTER_API_KEY=... ./orchat "prompt"

Interactively:

	./orchat

Directory-wide builds and checks now work, because the scratch program that
used to redeclare `func main` (`hello.go`) has been moved out of the tree:

	go build .
	go vet ./...

## Layout

	orchat.go                   the agent: chat loop, OpenRouter client, tools
	edit_test.go                edit tool tests
	poc_tools_test.go           translate + runbook tool tests (stubbed boundary)
	poc_tools_integration_test.go  same, against a real boundary if one is built
	go.mod                      module definition
	orchat                      compiled binary (go build -o orchat orchat.go)
	AGENTS.md                   this file
	unused-backup/              archived scratch files, kept out of the build

`unused-backup/` holds material that is not part of the program. It is kept
only for reference; nothing in the build imports it.

	unused-backup/hello.go       scratch net/http example (declared a second `main`)
	unused-backup/open.rc        raw OpenRouter completion via hget/webfs
	unused-backup/open2.rc       same, heredoc body variant
	unused-backup/open.sh        curl(1) variant (for hosts that have curl)
	unused-backup/open.json      sample request body
	unused-backup/cacert.pem     empty; TLS trust material placeholder
	unused-backup/orchat.go.bak  earlier revision of orchat.go, kept for diffing

Keep one `main` per package: do not move anything back into the repo root that
declares `func main`.

## Tools

`orchat.go` defines each tool twice: a `*Tool()` function returning the schema
the model sees, and a `run*()` function that executes a call. `dispatchTool`
routes by name. The tool set is built in `main` and can be trimmed with `-noexec`
(nothing), `-nosearch`, `-notranslate`, `-norunbook`.

### run_rc — the machine
- Implemented in `runRC` / `rcTool` in `orchat.go`.
- Runs `rc -c <command>`; `rc` is overridable with `$ORCHAT_RC`.
- stdout and stderr are combined; exit status is prefixed when nonzero;
  output is capped at `toolMaxOut` bytes.
- Bounded by `-rounds` (default `maxToolRounds`) tool rounds per user turn.

### translate — the fiber (bash -> rc)
- Implemented in `runTranslate` / `translateTool`.
- Shells out to the `posixrc` translator (`$ORCHAT_TRANSLATE`, default
  `posixrc` on `$path`): ONE bash command line -> ONE rc command line.
- Success returns the rc line on stdout; a **refusal is returned as text**, not
  an error, so the model can rewrite that one line. bash control flow
  (`if`/`for`/`while`/`case`/functions/`[[ ]]`/`$(( ))`) is refused by design.
- **Do not read the exit code on Plan 9**: Go maps every non-zero exit to 1
  (`syscall.Waitmsg.ExitStatus`), so refusal (3) and parse error (2) are
  indistinguishable; a refusal is recognised by the `refused:` stderr prefix.

### runbook — the base (which plan)
- Implemented in `runRunbook` / `runbookTool`.
- Runs the `runbook` dispatcher's `dispatch <task> plan9` stage
  (`$ORCHAT_RUNBOOK`), which prints `binding=<path> oracle=<kind> task=<name>`;
  the tool reads that binding and returns the native plan for `run_rc`.
- A missing runbook (dispatcher exit 4, stderr prefix `D0:`) is returned as
  text: the signal to fall back to `translate` + `run_rc`. Same caveat about
  exit codes as `translate`.
- The runbook library is a sibling `runbooks/` tree (the `plan9iso` repo); set
  `$RUNBOOKS` so the dispatcher finds it.

### Security note

This tool executes model-supplied shell commands as the current user with no
sandbox and no confirmation. Treat every run as hostile input. Keep the model
away from destructive commands, secrets in `#d`/`/env`, and the network.

## Configuration (environment)

	OPENROUTER_API_KEY   required; no key means immediate fatal error
	OPENROUTER_MODEL     default model id
	ORCHAT_API_BASE      endpoint override (e.g. a local mlx_lm.server)
	ORCHAT_RC            shell used by run_rc (default: rc)
	ORCHAT_TRANSLATE     posixrc binary for the translate tool (default: posixrc)
	ORCHAT_RUNBOOK       runbook dispatcher for the runbook tool (default: runbook)
	RUNBOOKS             the runbooks/ tree the dispatcher reads
	BRAVE_API_KEY        optional; enables the web_search tool
	ORCHAT_SAM           sam(1) used by the edit tool

Flags override defaults: `-model`, `-system`, `-reasoning`, `-noexec`,
`-nosearch`, `-notranslate`, `-norunbook`, `-rounds`, `-temp`, `-seed`, `-log`.

## Launching on the guest: orchat.rc

`orchat.rc` (repo root) is the launcher for the guest. It loads
`$home/lib/private/env`, puts `/usr/glenda/bin` on `$path` (where `posixrc` and
`runbook` live), sets `$RUNBOOKS`, checks the binaries exist, and runs orchat.

	rc /path/to/orchat.rc "your task here"     # one-shot
	rc /path/to/orchat.rc                      # interactive

It **always passes `-log`** (default `/tmp/orchat.log`, override `$ORCHAT_LOG`),
so every session is kept and can be read back -- the tool `logf` lines (USER,
round, tool, REFUSED, D0) are the session record. Override the binary with
`$ORCHAT_BIN` (default `/usr/glenda/bin/orchat`).

## rc(1) gotchas (9front)

Agents writing shell for this machine very often get this wrong:

- No `&&` / `||`: use `;` (and `if`).
- No `2>&1`: use `>[2=1]` (or `>[2]/dev/null`).
- No `$VAR` glob: `*` not `*.go`.
- Iterate with `for(i in ...)`; wrap side effects to keep stdout clean:
  `` `{cmd >[1=2]} ``.
- `grep -l` matches file *names* by default: use `grep -l -e pat files`.

## Testing

- Compile check the file under change: `go build -o /tmp/x <file>.go`.
- Directory builds are clean now that the second `main` is gone:
  `go build .` and `go vet ./...` both pass.
- Tests: `go test ./...` covers the edit, translate and runbook tools. The
  `poc_tools_test.go` cases stub the external boundary (a shell stub) so they
  are hermetic; `poc_tools_integration_test.go` runs the REAL translator and
  dispatcher when one is built and skips cleanly otherwise:

      go test ./...
      ORCHAT_TRANSLATE=/path/posixrc ORCHAT_RUNBOOK=/path/runbook \
        RUNBOOKS=/path/runbooks go test -run Integration -v ./...

## House rules

- Keep one `main` per package; the scratch `main` now lives in
  `unused-backup/` and must not be moved back.
- Do not commit secrets (`L.webcookies`, `/env`, `lib/private/*` are ignored).
- Prefer small, verifiable changes and report command output faithfully.

## Plan 9 documentation

The Plan 9 papers and their sources live under `/sys/doc` (singular `doc`;
there is no `/sys/docs` on this machine). Consult them for authoritative
answers about the system instead of guessing.

- Each paper has a troff source (`*.ms`) and a rendered copy (`*.pdf`, `*.ps`).
- `index.html` lists the whole collection; `title.ms`/`contents.ms` are front
  matter, and `preamble`/`docfonts` are build support, not papers.
- Subdirectories group related papers: `net`, `sam`, `acme`, `fs`, `venti`,
  `nupas`, `il`.
- Useful entry points: `9.ms` (system overview), `rc.ms`, `mk.ms`,
  `names.ms`, `utf.ms`, `unicode.ms`, `plumb.ms`, `auth.ms`, `fossil.ms`,
  and `comp.ms`/`prog4.ms`/`compiler.ms` for the toolchain.
- Read the `.ms` sources directly, e.g. `cat /sys/doc/rc.ms` (they are plain
  text). Man pages are separate, under `/sys/man`.
