# AGENTS.md

Guidance for automated agents working in this repository.

## Project

`gofun` is the first AI coding agent for Plan 9, written in Go. It is a
multi-turn chat client for the OpenRouter API that exposes a single tool,
`run_rc`, letting the model execute `rc(1)` commands on the local 9front
machine and read their output back.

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

	orchat.go        the agent: chat loop, OpenRouter client, run_rc tool
	go.mod           module definition
	orchat           compiled binary (go build -o orchat orchat.go)
	AGENTS.md        this file
	unused-backup/   archived scratch files, kept out of the build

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

## The run_rc tool

- Implemented in `runTool` / `rcTool` in `orchat.go`.
- Runs `rc -c <command>`; `rc` is overridable with `$ORCHAT_RC`.
- stdout and stderr are combined; exit status is prefixed when nonzero;
  output is capped at 8000 bytes.
- Bounded by `maxToolRounds` (currently 8) tool rounds per user turn.
- Set `ORCHAT_RC` to change the shell binary, e.g. for testing.
- `-noexec` disables the tool entirely (the model may still ask; nothing runs).

### Security note

This tool executes model-supplied shell commands as the current user with no
sandbox and no confirmation. Treat every run as hostile input. Keep the model
away from destructive commands, secrets in `#d`/`/env`, and the network.

## Configuration (environment)

	OPENROUTER_API_KEY   required; no key means immediate fatal error
	OPENROUTER_MODEL     default model id
	ORCHAT_RC            shell used by run_rc (default: rc)

Flags override defaults: `-model`, `-system`, `-noexec`, `-raw`.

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
- There is no unit test suite yet; add `_test.go` files per package.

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
