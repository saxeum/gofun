// orchat - multi-turn chat client for OpenRouter, with an rc tool.
//
// Usage:
//
//	orchat                     interactive chat
//	orchat prompt...           one turn, print reply, exit
//	somecmd | orchat           interactive, messages read from stdin
//	somecmd | orchat -lines    one message per line (pipelines)
//
// Interactive input is read as *messages*: consecutive lines, sent when you
// enter a blank line (or Ctrl-D).  This is what lets you paste a multi-line
// block -- e.g. the output of a failing rc command -- as a single message,
// whether the shell window is a rio window or an acme win(1) window.  A
// "you> " prompt (and ".. " for continuation lines) always shows where orchat
// is reading.  With -lines, each line is its own message (the old behaviour).
//
// Flags:
//
//	-model id            model (default deepseek/deepseek-v4.1-flash)
//	-system text         system prompt
//	-reasoning level     off|low|medium|high (default high)
//	-noreasoning         hide the model's reasoning stream
//	-noexec              disable all tools (run_rc, edit, web_search, translate, runbook)
//	-notranslate         disable the translate tool (bash->rc boundary)
//	-norunbook           disable the runbook tool (native-plan lookup)
//	-rounds n            max tool rounds per turn (default 64)
//	-lines               one message per line (pipelines); no prompts
//	-log file            append a structured log of the session
//	-v                   also echo log lines to stderr
//
// Replies stream to stdout as they arrive.  The model's reasoning streams to
// stderr with a "…" prefix (so pipeline output on stdout stays clean); the
// run_rc tool also logs to stderr.  Reads $OPENROUTER_API_KEY,
// $OPENROUTER_MODEL, $ORCHAT_RC.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

// endpoint is the OpenAI-compatible chat-completions URL.  It defaults to
// OpenRouter but can be pointed at any compatible server -- a local mlx_lm.server
// (http://127.0.0.1:8080/v1) for on-device evaluation, a fine-tune behind
// OpenRouter Private Endpoints, or a self-hosted vLLM/Ollama.  Override with
// $ORCHAT_API_BASE.
const defaultEndpoint = "https://openrouter.ai/api/v1/chat/completions"

var endpoint = envOr("ORCHAT_API_BASE", defaultEndpoint)

// maxToolRounds is the default bound on tool-call rounds per turn.
const maxToolRounds = 64

// nudgeAt is the round at which, if the model is still only calling tools,
// it is nudged to commit to an answer.
const nudgeAt = 8

// rcTimeout bounds a single run_rc command, so a non-terminating command
// cannot hang the whole agent.
const rcTimeout = 20 * time.Second

// requestTimeout bounds a single chat request (connect + stream).  A wedged
// connection fails here instead of waiting for the client's global timeout.
const requestTimeout = 180 * time.Second

// toolMaxOut caps how much a single tool result adds to the history.
const toolMaxOut = 4000

// historyBudget caps the total characters of history sent to the API.  Once
// exceeded, the oldest turns are dropped (the system prompt is always kept).
// ~4 chars/token, so this is roughly a 12k-token budget.
const historyBudget = 48000

// logOut receives the session log; io.Discard unless -log or -v is given.
var logOut io.Writer = io.Discard

// logf writes one timestamped log line.
func logf(format string, a ...any) {
	if logOut == nil {
		return
	}
	fmt.Fprintf(logOut, "%s ", time.Now().Format("2006-01-02 15:04:05.000"))
	fmt.Fprintf(logOut, format+"\n", a...)
}

// retryableError marks a transient API failure (429/5xx) worth retrying.
type retryableError struct{ err error }

func (e *retryableError) Error() string { return e.err.Error() }
func (e *retryableError) Unwrap() error { return e.err }

// sig is a stable signature of a tool call, for de-duplication.
func (tc toolCall) sig() string {
	return tc.Function.Name + "\x00" + tc.Function.Arguments
}

const defaultSystem = `You are an assistant running ON Plan 9 (9front), not Linux or macOS.

CRITICAL: Your training is overwhelmingly Linux/Unix, so your first instinct will
usually be WRONG here. Do not trust that instinct. Assume Linux/Bash knowledge
does NOT apply until you have verified it against Plan 9 sources.

Differences you must remember:
- The shell is rc(1), NOT bash/sh. Single quotes '...' are the only literal
  quotes; double quotes "..." group but still expand. There is no $() or
  backticks the way bash has them. Redirection differs: >[2], >[1=2], <[0=3],
  not 2>&1. Trace with 'flag x +', not 'set -x'. Environment lives in /env.
- There is no curl, wget, bash, /usr/local, /etc, or systemd. Fetch URLs with
  hget(1); POST with hget -p (inline body) or hget -P (body on stdin), and set
  headers with hget -r. URLs are served by webfs(4) under /mnt/web.
- man pages are 'man N name'. Text editing is sam(1)/acme(1), not vim/emacs.
  grep/sed/awk exist but are Plan 9 versions with different options.
- Paths: $home (/usr/<user>), /sys/src, /adm, /lib, /bin, /rc/bin.
- Go reads roots from /sys/lib/tls/ca.pem. Process info lives in /proc, but
  NEVER read /proc/N/wait for a process that may have no children: that read
  BLOCKS FOREVER by design (proc(3)). Use /proc/N/status for process state.

Because your priors are unreliable here, DEFAULT TO SEARCHING: before answering
how to do something on Plan 9 or before running commands, call web_search to load
accurate Plan 9 / 9front context and outweigh your Linux/Bash training. Prefer
official sources: 9front.org, man.9front.org, fqa.9front.org, cat-v.org,
github.com/9front, and the 9fans archives. Search first, then act.

You can run shell commands with run_rc (it runs rc -c on this machine), edit
files with the edit tool, search the web with web_search, cross bash to rc with
the translate tool, and look up a task's native plan with the runbook tool. To
change a file, prefer the edit tool: it replaces an exact string with another
(no regular expression and no shell quoting), so text containing Go punctuation
or rc metacharacters passes through literally. Use run_rc to read files (grep,
cat, sed -n) before editing. Verify against the system (run_rc) and against
sources (web_search) rather than trusting memory. Keep commands simple and safe.
Report output faithfully.

The translate tool takes ONE rc-command line's worth of bash -- a command,
pipeline, redirection, variable, $() command substitution, quotes, or glob. It
REJECTS bash program constructs: if, for, while, case, functions, [[ ]],
$(( )) arithmetic, subshells ( ), and { } blocks.

So when a task needs iteration or a branch, do NOT write a loop and do not give
up -- decompose it into single command lines and let the loop of tool calls be
the loop:

  1. first run a command that LISTS what you would have iterated over
     (e.g. run_rc after translate of  ls *.txt),
  2. then, for each item, translate + run_rc ONE command.

You are the loop. The tool call sequence is the script. A refused line is
FEEDBACK, not a dead end: read the refusal, rewrite that line as the plain
command it needs, and continue. A refusal is never a reason to write rc by hand
and never a reason to guess.

If a task cannot be expressed as single command lines at all (it genuinely needs
data-dependent branching inside rc), say so plainly instead of guessing: that is
a task outside the translator's subset, and honesty is required there.

The runbook tool returns a curated, native Plan 9 plan for a task: the BASE
layer, which the translator structurally cannot carry. Where a runbook exists,
use it -- a bash-shaped plan can translate perfectly and still be wrong here,
because it names the wrong files ($HOSTNAME is unset, there is no /proc/self, no
head/cut). Run the returned plan with run_rc VERBATIM; do not rewrite it. If the
task has no runbook the tool says so (exit 4); then fall back to translate +
run_rc. A runbook miss is honest: say you are improvising.

If you must PROVE which system you are on (e.g. "what OS is this?"), do not
answer from memory and do not trust a bare hostname: read the evidence. On Plan 9
there is no uname, no /etc/os-release, no /proc/version, no /proc/self -- their
ABSENCE is the proof it is not Linux, not a failed command. Positive evidence:
/dev/cputype, ls -d /dist/9front, ls -d /sys/src/9/pc64. There is a
system_identity runbook; use it. Cite what you read, not what you recall.`

// newTransport returns a Transport tuned for this agent.  DisableKeepAlives
// avoids the common failure where a pooled connection was closed while the
// session sat idle and the next request blocks on the dead socket (Plan 9's
// network stack does not always surface that promptly).
func newTransport() *http.Transport {
	return &http.Transport{
		DisableKeepAlives:   true,
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        1,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 20 * time.Second,
	}
}

var client = &http.Client{
	Timeout:   600 * time.Second,
	Transport: newTransport(),
}

// searchClient bounds a web search separately; a stalled search should not
// burn the long chat timeout.
var searchClient = &http.Client{
	Timeout:   15 * time.Second,
	Transport: newTransport(),
}

// toASCII is set from -ascii: when true, streamed text is transliterated so
// Plan 9's default fonts can render it.
var toASCII = true
var oneLine = flag.Bool("lines", false, "read one message per line (pipelines); disables paste-as-one-message and prompts")

// xlat is a streaming, rune-safe transliterator.  A multi-byte rune can be
// split across SSE deltas, so incomplete trailing bytes are held back until
// the next write (or Flush).
type xlat struct {
	pending []byte
	emit    func(string)
}

func (x *xlat) Write(b []byte) {
	if !toASCII {
		x.emit(string(b))
		return
	}
	x.pending = append(x.pending, b...)
	for len(x.pending) > 0 {
		r, size := utf8.DecodeRune(x.pending)
		if r == utf8.RuneError && size <= 1 && !utf8.FullRune(x.pending) {
			return // incomplete rune; wait for more
		}
		x.emit(asciify(r))
		x.pending = x.pending[size:]
	}
}

func (x *xlat) Flush() {
	if !toASCII {
		return
	}
	if len(x.pending) > 0 {
		x.emit(strings.ToValidUTF8(string(x.pending), ""))
		x.pending = nil
	}
}

// asciify maps common typographic Unicode to an ASCII equivalent that Plan 9
// fonts have glyphs for.  Everything else is returned unchanged.
func asciify(r rune) string {
	switch r {
	case '\u2018', '\u2019', '\u201a', '\u201b': // quotes
		return "'"
	case '\u201c', '\u201d', '\u201e', '\u201f':
		return "\""
	case '\u2013': // en dash
		return "-"
	case '\u2014', '\u2015': // em dash
		return "--"
	case '\u2026': // ellipsis
		return "..."
	case '\u00a0', '\u2007', '\u202f': // nbsp, figure space, narrow nbsp
		return " "
	case '\u2009', '\u200a', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006':
		return " " // various spaces
	case '\u2022', '\u00b7': // bullet, middle dot
		return "*"
	case '\u00d7':
		return "x"
	case '\u2010', '\u2011', '\u2012': // hyphens
		return "-"
	case '\u200b', '\u200c', '\u200d', '\ufeff', '\u00ad': // zero-width etc.
		return ""
	case '\u2192':
		return "->"
	case '\u2190':
		return "<-"
	case '\u2264':
		return "<="
	case '\u2265':
		return ">="
	case '\u2260':
		return "!="
	}
	if r == utf8.RuneError {
		return "?"
	}
	return string(r)
}

type toolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type msg struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type reasoning struct {
	Enabled *bool  `json:"enabled,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Exclude bool   `json:"exclude,omitempty"`
}

type request struct {
	Model         string         `json:"model"`
	Messages      []msg          `json:"messages"`
	Tools         []tool         `json:"tools,omitempty"`
	Stream        bool           `json:"stream"`
	StreamOptions map[string]any `json:"stream_options,omitempty"`
	Reasoning     *reasoning     `json:"reasoning,omitempty"`
	Temperature   *float64       `json:"temperature,omitempty"`
	Seed          *int           `json:"seed,omitempty"`
}

type tool struct {
	Type     string       `json:"type"`
	Function toolFunction `json:"function"`
}

type toolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// streamChunk is one SSE data frame.
type streamChunk struct {
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			Reasoning        string `json:"reasoning"`
			ReasoningDetails []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"reasoning_details"`
			ToolCalls []toolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
	} `json:"error"`
}

func searchTool() tool {
	return tool{
		Type: "function",
		Function: toolFunction{
			Name:        "web_search",
			Description: "Search the web (Brave) and return the top results as title/URL/description. Use this FIRST to load accurate Plan 9/9front context, since your training is mostly Linux and is often wrong here. Prefer 9front.org, man.9front.org, fqa.9front.org, cat-v.org, github.com/9front.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "the search query, e.g. '9front rc quoting' or 'plan9 hget post example'",
					},
					"count": map[string]any{
						"type":        "integer",
						"description": "number of results, 1-10 (default 5)",
					},
				},
				"required": []string{"query"},
			},
		},
	}
}

func rcTool() tool {
	return tool{
		Type: "function",
		Function: toolFunction{
			Name:        "run_rc",
			Description: "Run an rc(1) command line on the local Plan 9 machine and return its combined standard output and standard error.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "the rc command line to run, e.g. 'ls /usr/glenda'",
					},
				},
				"required": []string{"command"},
			},
		},
	}
}

// editTool describes the edit tool: exact-string file editing driven by sam(1).
func editTool() tool {
	return tool{
		Type: "function",
		Function: toolFunction{
			Name: "edit",
			Description: "Edit a text file on the local Plan 9 machine by exact string replacement, performed with the sam(1) editor. " +
				"PREFER this over run_rc for changing files: it needs no regular expression and no shell quoting, so text full of " +
				"Go's (){}*.= and / passes through literally. Give the exact existing text (copy it byte-for-byte, including " +
				"indentation) as old, and the replacement as new. By default old must match exactly once; otherwise nothing is " +
				"written. Set all=true to replace every occurrence. After writing, the file is re-read and the change verified, " +
				"and a small diff is returned so you can see what happened. Use run_rc to read files (grep/cat) before editing.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"file": map[string]any{
						"type":        "string",
						"description": "path of the file to edit, e.g. '/usr/glenda/soper/gofun/orchat.go'",
					},
					"old": map[string]any{
						"type":        "string",
						"description": "the exact existing text to replace; matched literally, byte-for-byte (must be non-empty)",
					},
					"new": map[string]any{
						"type":        "string",
						"description": "the replacement text (may be empty to delete the matched text)",
					},
					"all": map[string]any{
						"type":        "boolean",
						"description": "replace every occurrence of old (default false: require exactly one)",
					},
				},
				"required": []string{"file", "old", "new"},
			},
		},
	}
}

// translateTool describes the translate tool: the FIBER boundary, one bash
// command line in, one rc command line out (or a refusal).  The model thinks in
// bash; this tool -- not the model -- is the only writer of rc.
func translateTool() tool {
	return tool{
		Type: "function",
		Function: toolFunction{
			Name: "translate",
			Description: "Translate ONE bash/POSIX command line to Plan 9 rc(1), or refuse it. " +
				"Use this for every command you would otherwise hand to run_rc: it is the deterministic boundary " +
				"(posixrc) that crosses bash to rc, so you never write rc by hand. " +
				"It accepts a single command line -- a command, pipeline, redirection, variable, $(), quotes, glob. " +
				"It REFUSES bash program constructs: if, for, while, case, functions, [[ ]], $(( )), subshells ( ), { } blocks. " +
				"A refusal is FEEDBACK, not a dead end: read it and rewrite that one line as the plain command it needs. " +
				"To iterate, do not write a loop -- run a command that LISTS the items, then translate+run ONE command per item " +
				"(you are the loop). On success the result is the rc line; pass it VERBATIM to run_rc. On refusal the result is " +
				"the translator's own message (it starts with 'refused:').",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"bash": map[string]any{
						"type":        "string",
						"description": "one bash/POSIX command line, e.g. 'ls -l 2>&1 | grep foo > out.txt'",
					},
				},
				"required": []string{"bash"},
			},
		},
	}
}

// runbookTool describes the runbook tool: the BASE boundary, a task name in, a
// native, curated Plan 9 plan out (or a coverage refusal, exit 4).  The
// translator rewrites syntax, never intent; a runbook is the declared plan.
func runbookTool() tool {
	return tool{
		Type: "function",
		Function: toolFunction{
			Name: "runbook",
			Description: "Look up the PLAN for a task in the curated runbook library (the BASE layer): a task-shaped, " +
				"native Plan 9 plan, authored and verified for this machine. Use this when the task is one a runbook " +
				"covers, because a runbook encodes WHICH filesystem convention holds the answer -- something the " +
				"translator cannot: a bash-shaped plan can translate perfectly and still be wrong on Plan 9 " +
				"($HOSTNAME vs /dev/sysname, /proc/self vs /proc/N, no head/cut). On success the result is the native " +
				"rc plan plus its oracle kind: run it with run_rc VERBATIM -- do not rewrite it. If there is no runbook " +
				"for the task (exit 4) the result says so and lists the covered tasks; then fall back to translate + run_rc.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task": map[string]any{
						"type":        "string",
						"description": "the runbook task name, lower-case with underscores, e.g. 'process_observe'",
					},
					"os": map[string]any{
						"type":        "string",
						"description": "which native binding to fetch: 'plan9' (default) or 'linux'",
					},
				},
				"required": []string{"task"},
			},
		},
	}
}

func main() {
	model := flag.String("model", envOr("OPENROUTER_MODEL", "deepseek/deepseek-v4.1-flash"), "OpenRouter model id")
	system := flag.String("system", defaultSystem, "system prompt")
	effort := flag.String("reasoning", "high", "reasoning effort: off|low|medium|high")
	hideReason := flag.Bool("noreasoning", false, "hide the reasoning stream")
	ascii := flag.Bool("ascii", true, "transliterate typographic Unicode to ASCII (for Plan 9 fonts); -ascii=false keeps raw UTF-8")
	noexec := flag.Bool("noexec", false, "disable all tools (run_rc, edit, web_search, translate, runbook)")
	nosearch := flag.Bool("nosearch", false, "disable web_search (keeps run_rc and edit)")
	norunbook := flag.Bool("norunbook", false, "disable the runbook tool (native-plan lookup)")
	notranslate := flag.Bool("notranslate", false, "disable the translate tool (bash->rc boundary)")
	temp := flag.Float64("temp", -1, "sampling temperature; -1 leaves it unset (OpenRouter default)")
	seed := flag.Int("seed", -1, "sampling seed for reproducible runs; -1 leaves it unset")
	logPath := flag.String("log", "", "append a structured session log to this file")
	verbose := flag.Bool("v", false, "echo log lines to stderr too")
	rounds := flag.Int("rounds", maxToolRounds, "max tool rounds per turn")
	nudge := flag.Int("nudge", nudgeAt, "round at which to nudge the model to answer")
	flag.Parse()

	key := os.Getenv("OPENROUTER_API_KEY")
	// A local mlx_lm.server (or similar) ignores the key; only demand one when
	// we are actually talking to OpenRouter, so on-device eval needs no secret.
	if key == "" && endpoint == defaultEndpoint {
		fatal("$OPENROUTER_API_KEY is empty (or set $ORCHAT_API_BASE for a keyless local server)")
	}

	var reas *reasoning
	switch *effort {
	case "off", "":
		no := false
		reas = &reasoning{Enabled: &no}
	case "low", "medium", "high":
		reas = &reasoning{Enabled: boolp(true), Effort: *effort, Exclude: false}
	default:
		fatal("bad -reasoning %q (want off|low|medium|high)", *effort)
	}

	var tempP *float64
	if *temp >= 0 {
		tempP = temp
	}
	var seedP *int
	if *seed >= 0 {
		seedP = seed
	}

	var tools []tool
	if !*noexec {
		if !*nosearch {
			tools = append(tools, searchTool())
		}
		if !*notranslate {
			tools = append(tools, translateTool())
		}
		if !*norunbook {
			tools = append(tools, runbookTool())
		}
		tools = append(tools, rcTool(), editTool())
	}
	toASCII = *ascii

	// Logging.
	var sinks []io.Writer
	if *logPath != "" {
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			fatal("open log: %v", err)
		}
		defer f.Close()
		sinks = append(sinks, f)
	}
	if *verbose {
		sinks = append(sinks, os.Stderr)
	}
	if len(sinks) > 0 {
		logOut = io.MultiWriter(sinks...)
	}
	logf("=== orchat start model=%q reasoning=%q temp=%v seed=%v search=%v ascii=%v", *model, *effort, *temp, *seed, !*noexec && !*nosearch, toASCII)

	show := func(s string) { // raw reasoning text (reasoning stream)
		if !*hideReason && s != "" {
			fmt.Fprint(os.Stderr, s)
		}
	}

	history := []msg{{Role: "system", Content: *system}}

	if args := flag.Args(); len(args) > 0 {
		history = append(history, msg{Role: "user", Content: strings.Join(args, " ")})
		logf("USER %q", strings.Join(args, " "))
		if _, err := converseHistory(key, *model, history, tools, reas, tempP, seedP, show, *rounds, *nudge); err != nil {
			fatal("%v", err)
		}
		fmt.Println()
		return
	}

	in := bufio.NewReader(os.Stdin)
	for {
		line, err := readMessage(in)
		if err != nil && line == "" {
			fmt.Fprintln(os.Stderr) // EOF (Ctrl-D / window closed)
			break
		}
		if strings.TrimSpace(line) == "" {
			if err != nil {
				break
			}
			continue
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "quit", "exit", ":q":
			return
		}

		logf("USER %q", line)
		before := len(history)
		history = append(history, msg{Role: "user", Content: line})
		history, err = converseHistory(key, *model, history, tools, reas, tempP, seedP, show, *rounds, *nudge)
		if err != nil {
			logf("ERROR turn: %v", err)
			fmt.Fprintf(os.Stderr, "orchat: %v\n", err)
			history = history[:before] // drop the whole failed turn, keep it consistent
			continue
		}
		fmt.Println()
	}
}

// readMessage reads one user message: consecutive lines joined by newlines,
// terminated by a blank line or EOF.  This is what makes multi-line *paste*
// work -- whether orchat runs in a rio window (stdin is the window console)
// or an acme win window (stdin is a pipe fed by win(1)); the reader does not
// care how the terminal chunks the paste.  Type a message and press Enter
// twice (a blank line) to send it; Ctrl-D (or closing the window) also sends
// what is pending, then ends the session.
//
// A "you> " prompt is printed for the first line and ".. " for each
// continuation line, so it is always visible where orchat is reading.  The
// prompts go to stderr, keeping stdout clean.
//
// Run with -lines for the old behaviour (one message per line), which suits
// `cmd | orchat` pipelines and cannot show prompts.
func readMessage(in *bufio.Reader) (string, error) {
	if *oneLine {
		line, err := in.ReadString('\n')
		return strings.TrimRight(line, "\r\n"), err
	}
	var b strings.Builder
	first := true
	for {
		if first {
			fmt.Fprint(os.Stderr, "you> ")
		} else {
			fmt.Fprint(os.Stderr, ".. ")
		}
		line, err := in.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if first && err != nil && line == "" {
			return "", err // EOF before any input
		}
		first = false
		if strings.TrimSpace(line) == "" {
			// Blank line terminates the message (unless EOF also arrived,
			// in which case hand back what we have and let the caller end).
			if err != nil {
				return b.String(), nil
			}
			return b.String(), nil
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
		if err != nil {
			return b.String(), nil
		}
	}
}

// converseHistory runs one turn to completion (following tool calls) and
// returns the updated history, ending with the assistant's final message.
func converseHistory(key, model string, history []msg, tools []tool, reas *reasoning, temp *float64, seed *int, show func(string), rounds, nudgeAt int) ([]msg, error) {
	first := true
	nudged := false
	seen := map[string]string{} // tool-call signature -> prior result
	for round := 0; round < rounds; round++ {
		if !first {
			fmt.Fprintln(os.Stderr) // separate reply from the next round
		}
		first = false

		history = trimHistory(history)

		var m msg
		var err error
		for attempt := 1; ; attempt++ {
			m, err = streamTurn(key, model, history, tools, reas, temp, seed, show)
			var re *retryableError
			if err == nil || !errors.As(err, &re) || attempt >= 3 {
				break
			}
			wait := time.Duration(attempt) * 2 * time.Second // 2s, 4s
			logf("RETRY round=%d attempt=%d after %v: %v", round, attempt, wait, err)
			fmt.Fprintf(os.Stderr, "orchat: %v; retrying in %v\n", err, wait)
			time.Sleep(wait)
		}
		if err != nil {
			logf("ERROR round=%d stream: %v", round, err)
			return history, err
		}
		history = append(history, m)
		logf("round=%d assistant content=%d bytes tool_calls=%d", round, len(m.Content), len(m.ToolCalls))

		if len(m.ToolCalls) == 0 {
			return history, nil
		}
		for _, tc := range m.ToolCalls {
			sig := tc.sig()
			if tc.Function.Name == "web_search" {
				if prev, ok := seen[sig]; ok {
					logf("tool DEDUP %s", tc.Function.Name)
					fmt.Fprintf(os.Stderr, "[%s] (repeat, result reused)\n", tc.Function.Name)
					history = append(history, msg{Role: "tool", ToolCallID: tc.ID, Content: prev})
					continue
				}
			}
			out := dispatchTool(key, tc)
			if tc.Function.Name == "web_search" {
				seen[sig] = out.result
			}
			logf("tool %s result=%d bytes", tc.Function.Name, len(out.result))
			fmt.Fprintf(os.Stderr, "%s\n", out.trace)
			history = append(history, msg{Role: "tool", ToolCallID: tc.ID, Content: out.result})
		}

		// If the model keeps calling tools without answering, nudge it once
		// to commit, rather than churning until the round limit.
		if !nudged && round == nudgeAt {
			nudged = true
			history = append(history, msg{Role: "user", Content: "You have gathered enough information. Give your final answer now, without further tool calls."})
			fmt.Fprintln(os.Stderr, "[nudge] asking the model to answer")
			logf("NUDGE at round=%d", round)
		}
	}
	logf("ERROR stopped after %d tool rounds", rounds)
	return history, fmt.Errorf("stopped after %d tool rounds", rounds)
}

// trimHistory drops the oldest non-system messages so the total size stays
// under historyBudget.  It never removes the system prompt, and it always
// keeps whole tool-call/tool-result groups intact by trimming from the front.
func trimHistory(history []msg) []msg {
	size := 0
	for _, m := range history {
		size += len(m.Content)
	}
	if size <= historyBudget {
		return history
	}
	// keep history[0] (system); drop from index 1 forward until under budget.
	cut := 1
	for cut < len(history)-1 && size > historyBudget {
		size -= len(history[cut].Content)
		cut++
	}
	// A tool result must follow the assistant message that requested it, so
	// never start the trimmed history in the middle of a tool exchange: skip
	// forward to the next user turn.  If there is none, keep the last user
	// turn (the current one) so the request stays well-formed.
	if cut < len(history) && history[cut].Role != "user" {
		next := -1
		for i := cut; i < len(history); i++ {
			if history[i].Role == "user" {
				next = i
				break
			}
		}
		if next < 0 {
			for i := len(history) - 1; i >= 1; i-- {
				if history[i].Role == "user" {
					next = i
					break
				}
			}
		}
		if next > 0 {
			cut = next
		}
	}
	logf("TRIM dropped %d messages, size now %d", cut-1, size)
	out := make([]msg, 0, len(history)-cut+1)
	out = append(out, history[0])
	out = append(out, history[cut:]...)
	return out
}

// streamTurn performs one streaming request and returns the assembled message.
// Content is written to stdout as it arrives; reasoning to stderr via show.
func streamTurn(key, model string, history []msg, tools []tool, reas *reasoning, temp *float64, seed *int, show func(string)) (msg, error) {
	body, err := json.Marshal(request{
		Model:         model,
		Messages:      history,
		Tools:         tools,
		Stream:        true,
		StreamOptions: map[string]any{"include_usage": true},
		Reasoning:     reas,
		Temperature:   temp,
		Seed:          seed,
	})
	if err != nil {
		return msg{}, err
	}
	logf("POST %d messages, %d bytes", len(history), len(body))
	req, err := http.NewRequest("POST", endpoint, bytes.NewReader(body))
	if err != nil {
		return msg{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	// Bound a single request so a wedged connection fails (and can be retried)
	// rather than appearing hung.
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	req = req.WithContext(ctx)

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			logf("REQUEST TIMEOUT after %v", requestTimeout)
			return msg{}, &retryableError{fmt.Errorf("request timed out after %v", requestTimeout)}
		}
		return msg{}, err
	}
	defer resp.Body.Close()
	logf("connected in %v (status %s)", time.Since(start).Round(time.Millisecond), resp.Status)

	if resp.StatusCode != 200 {
		data, _ := io.ReadAll(resp.Body)
		body := truncate(string(data), 500)
		logf("HTTP %s: %s", resp.Status, body)
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			return msg{}, &retryableError{fmt.Errorf("%s: %s", resp.Status, body)}
		}
		return msg{}, fmt.Errorf("%s: %s", resp.Status, body)
	}

	var (
		content     strings.Builder
		tcs         []toolCall
		reasonShown bool
		tin, tout   int
	)
	out := &xlat{emit: func(s string) { fmt.Print(s) }}
	reason := &xlat{emit: show}
	if err := readSSE(resp.Body, func(c streamChunk) error {
		if c.Error != nil {
			return fmt.Errorf("%s", c.Error.Message)
		}
		if c.Usage != nil {
			tin, tout = c.Usage.PromptTokens, c.Usage.CompletionTokens
		}
		if len(c.Choices) == 0 {
			return nil
		}
		d := c.Choices[0].Delta
		if d.Content != "" {
			content.WriteString(d.Content)
			out.Write([]byte(d.Content))
		}
		if d.Reasoning != "" {
			if !reasonShown {
				show("[thinking] ") // ASCII marker, once
				reasonShown = true
			}
			reason.Write([]byte(d.Reasoning))
		}
		for _, t := range d.ToolCalls {
			tcs = mergeToolCall(tcs, t)
		}
		return nil
	}); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			logf("STREAM TIMEOUT after %v", requestTimeout)
			return msg{}, &retryableError{fmt.Errorf("stream timed out after %v", requestTimeout)}
		}
		return msg{}, err
	}
	out.Flush()
	reason.Flush()
	if reasonShown {
		show("\n")
	}
	if tin > 0 || tout > 0 {
		logf("usage prompt=%d completion=%d", tin, tout)
	}

	final := strings.TrimSpace(content.String())
	if final == "" && len(tcs) == 0 {
		return msg{}, fmt.Errorf("empty reply from model (status %s)", resp.Status)
	}
	return msg{Role: "assistant", Content: final, ToolCalls: tcs}, nil
}

// mergeToolCall accumulates a streaming tool-call delta into tcs (by index).
func mergeToolCall(tcs []toolCall, t toolCall) []toolCall {
	for len(tcs) <= t.Index {
		tcs = append(tcs, toolCall{Index: len(tcs)})
	}
	cur := &tcs[t.Index]
	if t.ID != "" {
		cur.ID = t.ID
	}
	if t.Type != "" {
		cur.Type = t.Type
	}
	if t.Function.Name != "" {
		cur.Function.Name = t.Function.Name
	}
	cur.Function.Arguments += t.Function.Arguments
	return tcs
}

// readSSE reads an OpenAI/OpenRouter event stream, calling fn per data frame.
func readSSE(r io.Reader, fn func(streamChunk) error) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if line != "" {
			if rest, ok := strings.CutPrefix(line, "data:"); ok {
				rest = strings.TrimSpace(rest)
				if rest == "[DONE]" {
					return nil
				}
				var c streamChunk
				if jerr := json.Unmarshal([]byte(rest), &c); jerr != nil {
					return fmt.Errorf("bad stream frame: %v", jerr)
				}
				if ferr := fn(c); ferr != nil {
					return ferr
				}
			}
			// other lines (event:, :comments, blank) are ignored
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

type toolResult struct {
	trace  string
	result string
}

// dispatchTool runs whatever tool the model asked for.
func dispatchTool(key string, tc toolCall) toolResult {
	switch tc.Function.Name {
	case "web_search":
		return runSearch(key, tc)
	case "run_rc":
		return runRC(tc)
	case "edit":
		return runEdit(tc)
	case "translate":
		return runTranslate(tc)
	case "runbook":
		return runRunbook(tc)
	default:
		return toolResult{"[" + tc.Function.Name + "] ?", "error: unknown tool " + tc.Function.Name}
	}
}

// braveResp is the subset of the Brave web search response we use.
type braveResp struct {
	Web struct {
		Results []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Description string `json:"description"`
		} `json:"results"`
	} `json:"web"`
}

func runSearch(key string, tc toolCall) toolResult {
	var args struct {
		Query string `json:"query"`
		Count int    `json:"count"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return toolResult{"[web_search] ?", "error: bad arguments: " + err.Error()}
	}
	if strings.TrimSpace(args.Query) == "" {
		return toolResult{"[web_search] ?", "error: empty query"}
	}
	if args.Count <= 0 || args.Count > 10 {
		args.Count = 5
	}
	bkey := os.Getenv("BRAVE_API_KEY")
	if bkey == "" {
		return toolResult{"[web_search] " + args.Query, "error: $BRAVE_API_KEY is empty"}
	}

	u := "https://api.search.brave.com/res/v1/web/search?count=" +
		fmt.Sprint(args.Count) + "&q=" + url.QueryEscape(args.Query)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return toolResult{"[web_search] " + args.Query, "error: " + err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", bkey)

	resp, err := searchClient.Do(req)
	if err != nil {
		return toolResult{"[web_search] " + args.Query, "error: " + err.Error()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return toolResult{"[web_search] " + args.Query, fmt.Sprintf("error: %s: %s", resp.Status, data)}
	}
	var r braveResp
	if err := json.Unmarshal(data, &r); err != nil {
		return toolResult{"[web_search] " + args.Query, "error: bad response: " + err.Error()}
	}
	if len(r.Web.Results) == 0 {
		return toolResult{"[web_search] " + args.Query, "(no results)"}
	}
	var b strings.Builder
	for i, hit := range r.Web.Results {
		fmt.Fprintf(&b, "%d. %s\n   %s\n   %s\n", i+1, hit.Title, hit.URL, hit.Description)
	}
	res := strings.TrimRight(b.String(), "\n")
	if len(res) > toolMaxOut {
		res = res[:toolMaxOut] + "\n...(truncated)"
	}
	return toolResult{"[web_search] " + args.Query, res}
}

func runRC(tc toolCall) toolResult {
	var args struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return toolResult{"[run_rc] ?", "error: bad arguments: " + err.Error()}
	}
	cmd := args.Command
	if strings.TrimSpace(cmd) == "" {
		return toolResult{"[run_rc] ?", "error: empty command"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), rcTimeout)
	defer cancel()

	// Capture output via a temp file, NOT a pipe.  On Plan 9 a grandchild that
	// outlives the shell (e.g. "server &") inherits the shell's descriptors and
	// keeps a pipe open after the shell exits, so CombinedOutput blocks until
	// that child finally dies -- WaitDelay cannot bound it because Plan 9 has no
	// way to invalidate the inherited fd.  A file has no such owner; we read it
	// once the shell process itself has exited.
	tmp, terr := os.CreateTemp("", "orchat-rc")
	if terr != nil {
		return toolResult{"[run_rc] " + cmd, "error: " + terr.Error()}
	}
	defer os.Remove(tmp.Name())

	c := exec.CommandContext(ctx, envOr("ORCHAT_RC", "rc"), "-c", cmd)
	c.Env = cleanEnv() // drop fn#* rc function exports (they print syntax-error noise)
	c.Stdin = nil
	c.Stdout = tmp
	c.Stderr = tmp
	err := c.Run()
	tmp.Seek(0, io.SeekStart)
	combined, _ := io.ReadAll(tmp)
	tmp.Close()
	out := string(combined)
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		out = fmt.Sprintf("(timeout after %s)\n%s", rcTimeout, out)
		logf("run_rc TIMEOUT cmd=%q", cmd)
	case err != nil:
		out = fmt.Sprintf("(exit: %v)\n%s", err, out)
	}
	if out == "" {
		out = "(no output)"
	}
	if len(out) > toolMaxOut {
		out = out[:toolMaxOut] + "\n...(truncated)"
	}
	return toolResult{"[run_rc] " + cmd, out}
}

// translateTimeout bounds one invocation of the bash->rc translator.
const translateTimeout = 10 * time.Second

// runTranslate is the FIBER tool: one bash command line -> one rc command line,
// or a refusal.  It shells out to the posixrc translator (override with
// $ORCHAT_TRANSLATE), the deterministic boundary that lets a bash-thinking model
// drive idiomatic rc without ever writing rc itself.  The translator runs on
// this machine (posixrc cross-compiles for plan9/amd64).
//
// The result mirrors the translator deliberately:
//
//	exit 0        the rc command line (stdout)
//	refusal       the translator's own message, verbatim, starting "refused:"
//	other error   prefixed "error:", including a missing translator binary
//
// A refusal is returned as plain text, not an error, because it is FEEDBACK the
// model acts on: it rewrites that one line as the plain command it needs.
//
// Exit codes are NOT trusted here: on Plan 9 Go maps every non-zero exit to 1
// (syscall.Waitmsg.ExitStatus returns 1 for any non-empty wait message), so the
// translator's 3 (refusal) and 2 (parse error) are indistinguishable by number.
// A refusal is therefore recognised by its "refused:" stderr prefix, which is
// what posixrc prints either way.
func runTranslate(tc toolCall) toolResult {
	var args struct {
		Bash string `json:"bash"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return toolResult{"[translate] ?", "error: bad arguments: " + err.Error()}
	}
	cmd := args.Bash
	if strings.TrimSpace(cmd) == "" {
		return toolResult{"[translate] ?", "error: empty bash command"}
	}
	trace := "[translate] " + cmd
	bin := envOr("ORCHAT_TRANSLATE", "posixrc")

	ctx, cancel := context.WithTimeout(context.Background(), translateTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, bin, cmd)
	c.Env = cleanEnv()
	var out, errb bytes.Buffer
	c.Stdout = &out
	c.Stderr = &errb
	err := c.Run()

	stdout := strings.TrimRight(out.String(), "\n")
	stderr := strings.TrimSpace(errb.String())
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return toolResult{trace, "error: cannot run translator " + bin + ": " + err.Error() +
				" (install the translator on $path, or set $ORCHAT_TRANSLATE)"}
		}
		if ee.ExitCode() == 3 || strings.HasPrefix(stderr, "refused:") {
			if stderr == "" {
				stderr = "refused: " + cmd
			}
			logf("translate REFUSED %q", cmd)
			return toolResult{trace + " -> refused", stderr}
		}
		msg := stderr
		if msg == "" {
			msg = err.Error()
		}
		return toolResult{trace + " -> error", "error: translator: " + msg}
	}
	if stdout == "" {
		return toolResult{trace + " -> ?", "error: translator produced no output"}
	}
	if len(stdout) > toolMaxOut {
		stdout = stdout[:toolMaxOut] + "\n...(truncated)"
	}
	return toolResult{trace, stdout}
}

// runbookTimeout bounds one invocation of the runbook dispatcher.
const runbookTimeout = 10 * time.Second

// runRunbook is the BASE tool: (task) -> the native plan for this OS, or a
// coverage refusal (exit 4).  It shells out to the runbook dispatcher (override
// with $ORCHAT_RUNBOOK), whose D0 stage selects a curated, task-shaped binding
// -- the thing the translator structurally cannot carry (WHICH plan to run, not
// HOW to write it).  It runs `runbook dispatch <task> <os>`, reads the binding
// the dispatcher names, and returns the plan for the model to feed to run_rc
// VERBATIM.
//
// Exit 4 (no runbook) is returned as plain text, not an error: it is the signal
// to fall back to translate + run_rc on the base-unsafe frontier.  As with
// translate, the numeric exit code is not trusted on Plan 9; a coverage refusal
// is recognised by the "D0:" prefix the dispatcher prints either way.
func runRunbook(tc toolCall) toolResult {
	var args struct {
		Task string `json:"task"`
		OS   string `json:"os"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return toolResult{"[runbook] ?", "error: bad arguments: " + err.Error()}
	}
	task := strings.TrimSpace(args.Task)
	if task == "" {
		return toolResult{"[runbook] ?", "error: empty task"}
	}
	target := "plan9"
	switch strings.ToLower(strings.TrimSpace(args.OS)) {
	case "", "plan9", "9front":
		target = "plan9"
	case "linux":
		target = "linux"
	default:
		return toolResult{"[runbook] " + task, "error: os must be plan9 or linux"}
	}
	trace := "[runbook] " + task
	bin := envOr("ORCHAT_RUNBOOK", "runbook")

	ctx, cancel := context.WithTimeout(context.Background(), runbookTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, bin, "dispatch", task, target)
	c.Env = cleanEnv()
	var out, errb bytes.Buffer
	c.Stdout = &out
	c.Stderr = &errb
	err := c.Run()

	stderr := strings.TrimSpace(errb.String())
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return toolResult{trace, "error: cannot run runbook dispatcher " + bin + ": " + err.Error() +
				" (install the runbook dispatcher on $path, or set $ORCHAT_RUNBOOK)"}
		}
		if ee.ExitCode() == 4 || strings.HasPrefix(stderr, "D0:") {
			logf("runbook NO-RUNBOOK task=%q", task)
			return toolResult{trace + " -> no runbook", stderr}
		}
		msg := stderr
		if msg == "" {
			msg = err.Error()
		}
		return toolResult{trace + " -> error", "error: runbook: " + msg}
	}

	// dispatch prints `binding=<path>`, `oracle=<kind>`, `task=<name>`.
	fields := map[string]string{}
	for _, ln := range strings.Split(out.String(), "\n") {
		k, v, ok := strings.Cut(ln, "=")
		if !ok {
			continue
		}
		fields[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	binding := fields["binding"]
	if binding == "" {
		return toolResult{trace + " -> ?", "error: runbook dispatch returned no binding path"}
	}
	plan, rerr := os.ReadFile(binding)
	if rerr != nil {
		return toolResult{trace + " -> error", "error: cannot read runbook binding " + binding + ": " + rerr.Error()}
	}
	gotTask := fields["task"]
	if gotTask == "" {
		gotTask = task
	}
	header := fmt.Sprintf("task=%s os=%s oracle=%s\nrun this plan with run_rc verbatim:\n",
		gotTask, target, fields["oracle"])
	res := header + string(plan)
	if len(res) > toolMaxOut {
		res = res[:toolMaxOut] + "\n...(truncated)"
	}
	return toolResult{trace + " -> " + binding, res}
}

// editTimeout bounds a single edit operation (sam plus the verify reread).
const editTimeout = 20 * time.Second

// runEdit performs an exact-string replacement on a file using sam(1).
//
// The approach avoids regular expressions entirely: we locate the literal
// occurrences in Go, convert each to a rune-character range, and hand sam a
// script of `#start,#end r <replacement-file>` commands (sam counts characters
// as runes).  Edits are emitted from the end of the file backwards so that
// earlier character addresses remain valid.  Afterwards the file is re-read and
// compared against the intended result; a mismatch is reported as an error.
func runEdit(tc toolCall) toolResult {
	var args struct {
		File string `json:"file"`
		Old  string `json:"old"`
		New  string `json:"new"`
		All  bool   `json:"all"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return toolResult{"[edit] ?", "error: bad arguments: " + err.Error()}
	}
	if strings.TrimSpace(args.File) == "" {
		return toolResult{"[edit] ?", "error: empty file"}
	}
	trace := "[edit] " + args.File
	if args.Old == "" {
		return toolResult{trace, "error: old is empty; refusing (this tool never rewrites a whole file blindly)"}
	}

	data, err := os.ReadFile(args.File)
	if err != nil {
		return toolResult{trace, "error: " + err.Error()}
	}
	before := string(data)

	// Locate every literal occurrence.
	var starts []int
	for i := 0; i+len(args.Old) <= len(before); {
		j := strings.Index(before[i:], args.Old)
		if j < 0 {
			break
		}
		starts = append(starts, i+j)
		i += j + len(args.Old)
	}
	switch {
	case len(starts) == 0:
		return toolResult{trace, "error: old text not found; nothing was written. Copy the text exactly as it appears."}
	case len(starts) > 1 && !args.All:
		return toolResult{trace, fmt.Sprintf(
			"error: old text matches %d times; nothing was written. Include more surrounding text to make it unique, or set all=true.",
			len(starts))}
	}

	// Replacement text -> temp file (sam reads it with `r`).
	rep, terr := os.CreateTemp("", "orchat-edit-new")
	if terr != nil {
		return toolResult{trace, "error: " + terr.Error()}
	}
	defer os.Remove(rep.Name())
	if _, werr := rep.WriteString(args.New); werr != nil {
		rep.Close()
		return toolResult{trace, "error: " + werr.Error()}
	}
	rep.Close()

	// Rune-character ranges [a,b), newest first.
	type span struct{ a, b int }
	spans := make([]span, 0, len(starts))
	oldRunes := utf8.RuneCountInString(args.Old)
	for _, s := range starts {
		a := utf8.RuneCountInString(before[:s])
		spans = append(spans, span{a, a + oldRunes})
	}
	var script strings.Builder
	for k := len(spans) - 1; k >= 0; k-- {
		fmt.Fprintf(&script, "#%d,#%d r %s\n", spans[k].a, spans[k].b, rep.Name())
	}
	script.WriteString("w\nq\n")

	// sam script -> temp file, fed to `sam -d <file>` on stdin.
	scr, serr := os.CreateTemp("", "orchat-edit-script")
	if serr != nil {
		return toolResult{trace, "error: " + serr.Error()}
	}
	defer os.Remove(scr.Name())
	if _, werr := scr.WriteString(script.String()); werr != nil {
		scr.Close()
		return toolResult{trace, "error: " + werr.Error()}
	}
	scr.Close()
	scrIn, oerr := os.Open(scr.Name())
	if oerr != nil {
		return toolResult{trace, "error: " + oerr.Error()}
	}
	defer scrIn.Close()

	// Capture sam output to a file, not a pipe (same reasoning as run_rc).
	out, cerr := os.CreateTemp("", "orchat-edit-out")
	if cerr != nil {
		return toolResult{trace, "error: " + cerr.Error()}
	}
	defer os.Remove(out.Name())

	ctx, cancel := context.WithTimeout(context.Background(), editTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, envOr("ORCHAT_SAM", "sam"), "-d", args.File)
	c.Env = cleanEnv()
	c.Stdin = scrIn
	c.Stdout = out
	c.Stderr = out
	runErr := c.Run()
	out.Seek(0, io.SeekStart)
	samOut, _ := io.ReadAll(out)
	out.Close()

	if ctx.Err() == context.DeadlineExceeded {
		return toolResult{trace, fmt.Sprintf("error: sam timed out after %s", editTimeout)}
	}

	// Re-read and verify against the intended result.
	afterData, rerr := os.ReadFile(args.File)
	if rerr != nil {
		return toolResult{trace, "error: reading back: " + rerr.Error()}
	}
	after := string(afterData)
	expected := before
	if args.All {
		expected = strings.ReplaceAll(before, args.Old, args.New)
	} else {
		expected = strings.Replace(before, args.Old, args.New, 1)
	}
	if after != expected {
		detail := strings.TrimSpace(string(samOut))
		if runErr != nil {
			detail = runErr.Error() + "; " + detail
		}
		if detail != "" {
			detail = " (sam said: " + truncate(detail, 300) + ")"
		}
		return toolResult{trace, "error: file did not change as intended; sam output did not match the requested edit" + detail}
	}

	n := len(starts)
	plural := "occurrence"
	if n != 1 {
		plural = "occurrences"
	}
	summary := fmt.Sprintf("ok: replaced %d %s; %d bytes -> %d bytes\n%s", n, plural, len(before), len(after), editDiff(before, after))
	if len(summary) > toolMaxOut {
		summary = summary[:toolMaxOut] + "\n...(truncated)"
	}
	return toolResult{trace, summary}
}

// editDiff renders the changed region of an edit as a compact, line-oriented
// diff, with up to context lines of surrounding text.  It compares before and
// after, trimming the common prefix and suffix, and shows the differing lines.
func editDiff(before, after string) string {
	if before == after {
		return "(no change)"
	}
	// Common prefix (bytes).
	p := 0
	for p < len(before) && p < len(after) && before[p] == after[p] {
		p++
	}
	// Common suffix (bytes), not overlapping the prefix.
	s := 0
	for s < len(before)-p && s < len(after)-p && before[len(before)-1-s] == after[len(after)-1-s] {
		s++
	}
	// Expand p and s to line boundaries.
	lineStart := strings.LastIndexByte(before[:p], '\n') + 1
	oldEnd := len(before) - s
	newEnd := len(after) - s
	if nl := strings.IndexByte(before[oldEnd:], '\n'); nl >= 0 {
		oldEnd += nl + 1
	} else {
		oldEnd = len(before)
	}
	if nl := strings.IndexByte(after[newEnd:], '\n'); nl >= 0 {
		newEnd += nl + 1
	} else {
		newEnd = len(after)
	}

	var b strings.Builder
	b.WriteString("--- old\n")
	for _, ln := range splitKeepNL(before[lineStart:oldEnd]) {
		b.WriteString("-" + trimNL(ln) + "\n")
	}
	b.WriteString("+++ new\n")
	for _, ln := range splitKeepNL(after[lineStart:newEnd]) {
		b.WriteString("+" + trimNL(ln) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func splitKeepNL(s string) []string {
	if s == "" {
		return nil
	}
	return strings.SplitAfter(s, "\n")
}

func trimNL(s string) string { return strings.TrimSuffix(s, "\n") }

// cleanEnv returns os.Environ() with rc function exports (fn#*) removed.
func cleanEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "fn#") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func boolp(b bool) *bool { return &b }

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func fatal(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "orchat: "+format+"\n", a...)
	os.Exit(1)
}
