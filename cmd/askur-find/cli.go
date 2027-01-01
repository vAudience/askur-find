// SPDX-License-Identifier: AGPL-3.0-only

package main

// Dispatch, the {data,error,meta} envelope, and the flags several commands share.

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	version "github.com/itsatony/go-version"
	askurfind "github.com/vAudience/askur-find"
	"github.com/vAudience/askur-find/internal/visible"
)

// Subcommand names.
const (
	cmdInit      = "init"
	cmdIngest    = "ingest"
	cmdReconcile = "reconcile"
	cmdRetrieve  = "retrieve"
	cmdList      = "list"
	cmdValidate  = "validate"
	cmdBackfill  = "backfill"
	cmdHealth    = "health"
	cmdStats     = "stats"
	cmdTombstone = "tombstone"
	// Event-log segments.
	cmdSegments      = "segments"
	cmdSegmentDelete = "segment-delete"
	cmdVersion       = "version"
)

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2

	commaSep = ","
)

// openCollection is a variable so that tests can open collections with a fake
// embedder.
var openCollection = askurfind.Open

// runCLI parses args and dispatches to a subcommand, returning a process exit
// code. stdout carries command OUTPUT; stderr carries logs/usage.
func runCLI(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usageText)
		return exitUsage
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case cmdInit:
		return runInit(rest)
	case cmdIngest:
		return runSync(ctx, cmd, rest, false)
	case cmdReconcile:
		return runSync(ctx, cmd, rest, true)
	case cmdRetrieve:
		return runRetrieve(ctx, rest)
	case cmdList:
		return runList(ctx, rest)
	case cmdValidate:
		return runValidate(rest)
	case cmdBackfill:
		return runBackfill(ctx, rest)
	case cmdHealth:
		return runHealth(ctx, rest)
	case cmdStats:
		return runStats(ctx, rest)
	case cmdTombstone:
		return runTombstone(ctx, rest)
	case cmdSegments:
		return runSegments(ctx, rest)
	case cmdSegmentDelete:
		return runSegmentDelete(ctx, rest)
	case cmdVersion, "-v", "-version", "--version":
		_, _ = fmt.Fprintln(os.Stdout, "askur-find "+versionString())
		return exitOK
	case "help", "-h", "-help", "--help":
		_, _ = fmt.Fprintln(os.Stdout, usageText)
		return exitOK
	case cmdMCP:
		return runMCP(ctx, rest)
	case cmdMap, cmdOpen, cmdFind:
		return runCode(ctx, cmd, rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s\n", cmd, usageText)
		return exitUsage
	}
}

const usageText = `askur-find. Usage:
  askur-find init <folder>
  askur-find ingest <folder> [--json]
  askur-find reconcile <folder> [--json]
  askur-find retrieve <folder> --query <q> [--mode semantic|lexical|hybrid|list] [--top-k N] [filters] [--json]
  askur-find list <folder> [--sort created_at|importance|confidence] [--limit N] [filters] [--json]
  askur-find validate <folder> [--json]
  askur-find backfill <folder> [--json]                          embed pending/re-stamp chunks
  askur-find health <folder> [--json]                            two-axis index/embedder health (exit 1 if unhealthy)
  askur-find stats <folder> [--json]                             per-subpath memo/chunk/pending counts
  askur-find tombstone <folder> --memo-ids a,b | --source-ids x,y [--json]
  askur-find segments <folder> [--json]                          event-log segments: offset, prefix hash, counts, line issues
  askur-find segment-delete <folder> --segments a,b [--compact] [--json]

code and notes (any directory or git work tree, no config needed; nothing from it is ever run):
  askur-find find <words…> | <Name> <Name>… | "question one" "question two"
           [--path p,q] [--lang go,ts,py,md] [--kind func,type,text] [--since rev|date]
  askur-find open <handle | path#name | path:from-to[,from-to] | path> …
  askur-find map [path]
  all three: [--repo dir] [--budget tokens] [--more handle] [--json]
  askur-find mcp [--repo dir]…      the same three as read-only MCP tools on stdin/stdout

  askur-find version

filters: --scope --memory-type --status --project --data-origin --entities a,b --topics a,b --outcome a,b --subpath <prefix> --include-expired
document kinds: --doc-kind memo|event|memo,event (default: memo)
event filters: --event-kind a,b --role a,b --channel a,b --source-prefix <p> --sender a,b --trust-tier a,b
  --exclude-trust-tier a,b --untrusted-in true|false --sensitive-in true|false --thread a,b --session a,b
  --segment a,b --ts-from <RFC3339> --ts-to <RFC3339>`

// ---- {data,error,meta} envelope ----

type cliEnvelope struct {
	Data  any       `json:"data"`
	Error *cliError `json:"error"`
	Meta  cliMeta   `json:"meta"`
}

type cliError struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Details map[string]string `json:"details,omitempty"`
}

type cliMeta struct {
	Version string `json:"version"`
	Command string `json:"command"`
}

func versionString() string {
	info, err := version.Get()
	if err != nil {
		return "unknown"
	}
	return info.Project.Version
}

// emit writes the result. In JSON mode it writes the full envelope; otherwise the
// human summary produced by summarize.
func emit(w io.Writer, command string, data any, jsonMode bool, summarize func() string) {
	if jsonMode {
		if err := visible.WriteJSON(w, cliEnvelope{
			Data: data, Meta: cliMeta{Version: versionString(), Command: command},
		}); err != nil {
			fmt.Fprintf(os.Stderr, "error: the answer could not be written: %s\n", visible.Text(err.Error()))
		}
		return
	}
	// What is quoted in the summary is cleaned where it is put in, so that it
	// keeps to its line; this is for what was forgotten there.
	_, _ = fmt.Fprintln(w, visible.Text(summarize()))
}

// fail writes an error envelope/message and returns the error exit code.
func fail(command string, jsonMode bool, err error) int {
	if jsonMode {
		_ = visible.WriteJSON(os.Stdout, cliEnvelope{
			Error: toCLIError(err), Meta: cliMeta{Version: versionString(), Command: command},
		})
	} else {
		// The message may quote a file or a server.
		fmt.Fprintf(os.Stderr, "error: %s\n", visible.Text(err.Error()))
	}
	return exitError
}

func toCLIError(err error) *cliError {
	return &cliError{Code: "ASKUR_FIND_CLI_ERROR", Message: err.Error()}
}

// ---- shared flag wiring ----

// filterFlags holds the metadata-filter flags common to retrieve/list.
type filterFlags struct {
	scope, memoryType, status string
	project, dataOrigin       string
	entities, topics          string
	outcome, subpath          string
	includeExpired            bool

	// Document kinds and event filters.
	docKind, eventKind, role, channel, sourcePrefix string
	sender, trustTier, excludeTrustTier             string
	untrustedIn, sensitiveIn                        string
	thread, session, segment, tsFrom, tsTo          string
}

func registerFilterFlags(fs *flag.FlagSet) *filterFlags {
	f := &filterFlags{}
	fs.StringVar(&f.scope, "scope", "", "filter by scope")
	fs.StringVar(&f.memoryType, "memory-type", "", "filter by memory_type")
	fs.StringVar(&f.status, "status", "", "filter by status (default: active only)")
	fs.StringVar(&f.project, "project", "", "filter by project")
	fs.StringVar(&f.dataOrigin, "data-origin", "", "filter by data_origin")
	fs.StringVar(&f.entities, "entities", "", "comma-separated entities (match ANY)")
	fs.StringVar(&f.topics, "topics", "", "comma-separated topics (match ANY)")
	fs.StringVar(&f.outcome, "outcome", "", "comma-separated outcome labels (match ANY)")
	fs.StringVar(&f.subpath, "subpath", "", "folder-subtree prefix (segment-aware)")
	fs.BoolVar(&f.includeExpired, "include-expired", false, "include expired memos")
	fs.StringVar(&f.docKind, "doc-kind", "", "comma-separated document kinds: memo,event (default memo)")
	fs.StringVar(&f.eventKind, "event-kind", "", "comma-separated event kinds")
	fs.StringVar(&f.role, "role", "", "comma-separated event roles")
	fs.StringVar(&f.channel, "channel", "", "comma-separated event source channels")
	fs.StringVar(&f.sourcePrefix, "source-prefix", "", "literal prefix of the event source")
	fs.StringVar(&f.sender, "sender", "", "comma-separated sender refs")
	fs.StringVar(&f.trustTier, "trust-tier", "", "comma-separated trust tiers to allow")
	fs.StringVar(&f.excludeTrustTier, "exclude-trust-tier", "", "comma-separated trust tiers to exclude")
	fs.StringVar(&f.untrustedIn, "untrusted-in", "", "taint.untrusted_in must equal (true|false)")
	fs.StringVar(&f.sensitiveIn, "sensitive-in", "", "taint.sensitive_in must equal (true|false)")
	fs.StringVar(&f.thread, "thread", "", "comma-separated thread ids")
	fs.StringVar(&f.session, "session", "", "comma-separated session ids")
	fs.StringVar(&f.segment, "segment", "", "comma-separated segment ids")
	fs.StringVar(&f.tsFrom, "ts-from", "", "event ts lower bound, inclusive (RFC3339)")
	fs.StringVar(&f.tsTo, "ts-to", "", "event ts upper bound, inclusive (RFC3339)")
	return f
}

func (f *filterFlags) toFilter() (askurfind.Filter, error) {
	flt := askurfind.Filter{IncludeExpired: f.includeExpired}
	if f.scope != "" {
		flt.Scopes = []askurfind.Scope{askurfind.Scope(f.scope)}
	}
	if f.memoryType != "" {
		flt.MemoryTypes = []askurfind.MemoryType{askurfind.MemoryType(f.memoryType)}
	}
	if f.status != "" {
		flt.Statuses = []askurfind.MemoStatus{askurfind.MemoStatus(f.status)}
	}
	flt.Project = f.project
	flt.DataOrigin = f.dataOrigin
	flt.EntitiesAny = splitCSV(f.entities)
	flt.TopicsAny = splitCSV(f.topics)
	flt.Outcomes = splitCSV(f.outcome)
	flt.SubpathPrefix = f.subpath
	flt.DocKinds = toEnums[askurfind.DocKind](splitCSV(f.docKind))
	for _, k := range flt.DocKinds {
		if k != askurfind.DocKindMemo && k != askurfind.DocKindEvent {
			return askurfind.Filter{}, fmt.Errorf(fmtDocKindErr, k)
		}
	}
	ev, err := f.toEventFilter()
	if err != nil {
		return askurfind.Filter{}, err
	}
	flt.Event = ev
	return flt, nil
}

// toEventFilter maps the event flags; malformed bool/time values are usage
// errors, never silently "no constraint".
func (f *filterFlags) toEventFilter() (askurfind.EventFilter, error) {
	ev := askurfind.EventFilter{
		Kinds:        toEnums[askurfind.EventKind](splitCSV(f.eventKind)),
		Roles:        toEnums[askurfind.EventRole](splitCSV(f.role)),
		Channels:     splitCSV(f.channel),
		SourcePrefix: f.sourcePrefix,
		SenderRefs:   splitCSV(f.sender),
		ThreadIDs:    splitCSV(f.thread),
		SessionIDs:   splitCSV(f.session),
		Segments:     splitCSV(f.segment),
	}
	var err error
	if ev.TrustTiers, err = parseTrustTiers(flagTrustTier, f.trustTier); err != nil {
		return ev, err
	}
	if ev.ExcludeTrustTiers, err = parseTrustTiers(flagExcludeTrustTier, f.excludeTrustTier); err != nil {
		return ev, err
	}
	if ev.UntrustedIn, err = parseOptBool(flagUntrustedIn, f.untrustedIn); err != nil {
		return ev, err
	}
	if ev.SensitiveIn, err = parseOptBool(flagSensitiveIn, f.sensitiveIn); err != nil {
		return ev, err
	}
	if ev.TSFrom, err = parseOptTime(flagTSFrom, f.tsFrom); err != nil {
		return ev, err
	}
	if ev.TSTo, err = parseOptTime(flagTSTo, f.tsTo); err != nil {
		return ev, err
	}
	return ev, nil
}

// Flag names quoted in parse errors.
const (
	flagTrustTier        = "--trust-tier"
	flagExcludeTrustTier = "--exclude-trust-tier"
	fmtTrustTierErr      = "%s: unknown tier %q (owner|org|attested-peer|known|unknown|hostile)"
	flagUntrustedIn      = "--untrusted-in"
	flagSensitiveIn      = "--sensitive-in"
	flagTSFrom           = "--ts-from"
	flagTSTo             = "--ts-to"
	fmtFlagValueErr      = "%s: %w"
	fmtDocKindErr        = "--doc-kind: unknown kind %q (memo|event)"
)

// parseTrustTiers reads a list of tiers. A value that is no tier, or a list of
// nothing but commas, is an error: an exclusion must not be empty unnoticed.
func parseTrustTiers(name, v string) ([]askurfind.TrustTier, error) {
	if v == "" {
		return nil, nil
	}
	tiers := toEnums[askurfind.TrustTier](splitCSV(v))
	if len(tiers) == 0 {
		return nil, fmt.Errorf(fmtTrustTierErr, name, v)
	}
	for _, t := range tiers {
		if !t.Valid() {
			return nil, fmt.Errorf(fmtTrustTierErr, name, t)
		}
	}
	return tiers, nil
}

func parseOptBool(name, v string) (*bool, error) {
	if v == "" {
		return nil, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return nil, fmt.Errorf(fmtFlagValueErr, name, err)
	}
	return &b, nil
}

func parseOptTime(name, v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	ts, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return nil, fmt.Errorf(fmtFlagValueErr, name, err)
	}
	return &ts, nil
}

func toEnums[T ~string](v []string) []T {
	if len(v) == 0 {
		return nil
	}
	out := make([]T, len(v))
	for i, x := range v {
		out[i] = T(x)
	}
	return out
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, commaSep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// popFolder extracts the leading <folder> positional and returns the remaining
// args for flag parsing. This is required because Go's flag package stops at the
// first non-flag arg, so a folder-first layout (`askur-find retrieve <folder> --flag`)
// would otherwise leave all flags unparsed.
func popFolder(args []string) (folder string, rest []string, ok bool) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "error: <folder> argument required as the first argument")
		return "", nil, false
	}
	return filepath.Clean(args[0]), args[1:], true
}
