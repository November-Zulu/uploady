// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Command uploady is an event-driven upload inbox: files dropped into a
// watched directory are transferred to an rclone remote and removed locally
// only after their delivery has been verified.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/November-Zulu/uploady/internal/api"
	"github.com/November-Zulu/uploady/internal/app"
	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/redact"
	"github.com/November-Zulu/uploady/internal/remote"
)

const usage = `uploady - event-driven upload inbox built on Syncthing's watcher and rclone

Usage:
  uploady <command> [flags]

Commands:
  run         Run the service (add --once to drain the inboxes and exit)
  validate    Check the configuration, source directories and remotes
  dry-run     Show what would be transferred, without changing anything
  status      Show queue depth, transfers, throughput, errors and health
  history     Show recently completed transfers
  reconcile   Ask the running service to rescan its inboxes now
  retry       Ask the running service to retry failed files now
  api         Call the API of the running service (add, change and remove
              pairs and connections, settings, and everything else)
  version     Print version information

Every command accepts --config <file>. Without it the configuration is read
from $UPLOADY_CONFIG, ~/.config/uploady/config.toml or /etc/uploady/config.toml.

Run "uploady <command> --help" for the flags of a command.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// Exit codes.
const (
	exitOK       = 0
	exitError    = 1
	exitUsage    = 2
	exitDegraded = 3
)

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "run":
		return cmdRun(args, stderr)
	case "validate", "check":
		return cmdValidate(args, stdout, stderr)
	case "dry-run", "dryrun":
		return cmdDryRun(args, stdout, stderr)
	case "status":
		return cmdStatus(args, stdout, stderr)
	case "history":
		return cmdHistory(args, stdout, stderr)
	case "reconcile":
		return cmdPost(args, stdout, stderr, "reconcile", "/v1/reconcile")
	case "retry":
		return cmdPost(args, stdout, stderr, "retry", "/v1/retry")
	case "api":
		return cmdAPI(args, stdout, stderr, os.Stdin)
	case "paths":
		return cmdPaths(args, stdout, stderr)
	case "version", "--version", "-v":
		return cmdVersion(stdout)
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "uploady: unknown command %q\n\n%s", cmd, usage)
		return exitUsage
	}
}

// flags returns a flag set with the common --config flag.
func flags(name string, stderr io.Writer, summary string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet("uploady "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "configuration `file`")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "%s\n\nUsage: uploady %s [flags]\n\nFlags:\n", summary, name)
		fs.PrintDefaults()
	}
	return fs, cfgPath
}

func parse(fs *flag.FlagSet, args []string) (code int, ok bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK, false
		}
		return exitUsage, false
	}
	return 0, true
}

func loadConfig(path string, stderr io.Writer) (*config.Config, bool) {
	if path == "" {
		path = config.DefaultPath()
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(stderr, "uploady: configuration is not valid:\n%v\n", indent(err.Error()))
		return nil, false
	}
	return cfg, true
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}

func cmdRun(args []string, stderr io.Writer) int {
	fs, cfgPath := flags("run", stderr, "Run the upload inbox service.")
	once := fs.Bool("once", false, "transfer what is in the inboxes, then exit")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	cfg, ok := loadConfig(*cfgPath, stderr)
	if !ok {
		return exitError
	}
	log := app.NewLogger(cfg, stderr)
	ctx, cancel := app.WithSignals(context.Background(), log)
	defer cancel()
	err := app.Run(ctx, cfg, log, app.RunOptions{Once: *once})
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, app.ErrRestart):
		// The service manager starts the service again.
		return exitOK
	case errors.Is(err, engine.ErrIncomplete):
		log.Error("not everything could be delivered; the remaining files are still in their inbox")
		return exitDegraded
	case errors.Is(err, journal.ErrLocked):
		log.Error("another uploady process is already running with this state directory", "state_dir", cfg.Service.StateDir)
		return exitError
	default:
		log.Error("uploady failed", "error", err)
		return exitError
	}
}

func cmdValidate(args []string, stdout, stderr io.Writer) int {
	fs, cfgPath := flags("validate", stderr, "Check the configuration without changing anything.")
	probe := fs.Bool("probe", false, "also contact every destination")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	cfg, ok := loadConfig(*cfgPath, stderr)
	if !ok {
		return exitError
	}
	log := quietLogger(stderr)
	problems := app.Validate(context.Background(), cfg, log, *probe)
	failed := false
	for _, p := range problems {
		fmt.Fprintln(stdout, p)
		failed = failed || !p.Warning
	}
	if failed {
		return exitError
	}
	fmt.Fprintf(stdout, "%s: configuration is valid (%d inbox(es))\n", cfg.Path, len(cfg.Inboxes))
	for _, in := range cfg.Inboxes {
		fmt.Fprintf(stdout, "  %-16s %s -> %s  (verify=%s, recheck=%s, on_conflict=%s, stable_for=%s)\n",
			in.Name, in.Source, redactDest(in.Destination), in.Verify, in.SourceRecheck, in.OnConflict, in.StableFor.D())
	}
	return exitOK
}

func cmdDryRun(args []string, stdout, stderr io.Writer) int {
	fs, cfgPath := flags("dry-run", stderr, "Show what would be transferred. Nothing is uploaded, deleted or recorded.")
	offline := fs.Bool("offline", false, "do not contact the destinations (collisions are not detected)")
	asJSON := fs.Bool("json", false, "print JSON")
	inbox := fs.String("inbox", "", "only this inbox `name`")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	cfg, ok := loadConfig(*cfgPath, stderr)
	if !ok {
		return exitError
	}
	log := quietLogger(stderr)
	if err := app.InspectRemote(cfg, log); err != nil {
		fmt.Fprintf(stderr, "uploady: %v\n", err)
		return exitError
	}
	ctx, cancel := app.WithSignals(context.Background(), log)
	defer cancel()

	var plans []*engine.Plan
	code := exitOK
	found := false
	for _, in := range cfg.Inboxes {
		if *inbox != "" && in.Name != *inbox {
			continue
		}
		found = true
		plan, err := engine.DryRun(ctx, in, *offline, log)
		if err != nil {
			fmt.Fprintf(stderr, "uploady: inbox %s: %v\n", in.Name, err)
			code = exitError
			continue
		}
		plans = append(plans, plan)
	}
	if !found {
		fmt.Fprintf(stderr, "uploady: no inbox named %q\n", *inbox)
		return exitError
	}
	if *asJSON {
		writeJSON(stdout, plans)
		return code
	}
	for _, plan := range plans {
		fmt.Fprintf(stdout, "inbox %s: %s -> %s\n", plan.Inbox, plan.Source, plan.Destination)
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		for _, item := range plan.Items {
			target := item.DestName
			if item.Detail != "" {
				target += "  (" + item.Detail + ")"
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", item.Action, humanBytes(item.Size), item.File, target)
		}
		tw.Flush()
		fmt.Fprintf(stdout, "  %d file(s), %s; %d excluded, %d symlink(s)/special file(s) ignored\n\n",
			len(plan.Items), humanBytes(plan.Bytes), plan.Excluded, plan.SkippedSpecial)
	}
	if *offline {
		fmt.Fprintln(stdout, "The destinations were not contacted: collisions were not checked.")
	}
	fmt.Fprintln(stdout, "Dry run: nothing was transferred or deleted.")
	return code
}

func cmdStatus(args []string, stdout, stderr io.Writer) int {
	fs, cfgPath := flags("status", stderr, "Show the state of the running service. Exits 3 if it is degraded.")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	cfg, ok := loadConfig(*cfgPath, stderr)
	if !ok {
		return exitError
	}
	var st engine.Status
	if _, err := api.NewClient(cfg.Service.StatusSocket).Get("/v1/status", &st); err != nil {
		fmt.Fprintf(stderr, "uploady: %v\n", err)
		return exitError
	}
	if *asJSON {
		writeJSON(stdout, st)
	} else {
		printStatus(stdout, &st)
	}
	if !st.Healthy {
		return exitDegraded
	}
	return exitOK
}

func printStatus(w io.Writer, st *engine.Status) {
	health := "healthy"
	if !st.Healthy {
		health = "DEGRADED"
	}
	t := st.Totals
	fmt.Fprintf(w, "uploady %s - %s - up %s\n", st.Version, health, (time.Duration(st.UptimeS) * time.Second).String())
	for _, reason := range st.Reasons {
		fmt.Fprintf(w, "  ! %s\n", reason)
	}
	fmt.Fprintf(w, "queue: %d (settling %d, queued %d, active %d, retrying %d, held %d, waiting for destination %d)\n",
		t.QueueDepth, t.Settling, t.Queued, t.Active, t.Retrying, t.Held, t.WaitingOnline)
	fmt.Fprintf(w, "throughput: %s/s   delivered since start: %d file(s), %s   lifetime: %d file(s), %s\n",
		humanBytes(int64(t.SpeedBps)), t.Delivered, humanBytes(t.DeliveredBytes), t.LifetimeFiles, humanBytes(t.LifetimeBytes))
	fmt.Fprintf(w, "failed attempts: %d   integrity failures: %d\n", t.Failures, t.IntegrityFailures)
	for _, in := range st.Inboxes {
		state := "online"
		switch {
		case in.SourceError != "":
			state = "SOURCE UNAVAILABLE: " + in.SourceError
		case !in.Online && in.DestinationError != "":
			state = "OFFLINE: " + in.DestinationError
		case !in.Online:
			state = "connecting"
		}
		fmt.Fprintf(w, "\ninbox %s: %s -> %s\n", in.Name, in.Source, in.Destination)
		fmt.Fprintf(w, "  destination: %s\n", state)
		watcher := in.Watcher
		if in.WatcherError != "" {
			watcher += " (" + in.WatcherError + ")"
		}
		lastScan := "never"
		if in.LastScan != nil {
			lastScan = fmt.Sprintf("%s ago (%d ms)", time.Since(*in.LastScan).Round(time.Second), in.LastScanMillis)
		}
		fmt.Fprintf(w, "  watcher: %s   scans: %d   last scan: %s\n", watcher, in.Scans, lastScan)
		fmt.Fprintf(w, "  settling %d, queued %d, active %d, retrying %d, held %d, waiting for destination %d\n",
			in.Settling, in.Queued, in.Active, in.Retrying, in.Held, in.WaitingOnline)
		fmt.Fprintf(w, "  delivered %d (%s), already present %d, conflict copies %d, failed attempts %d, integrity failures %d\n",
			in.Delivered, humanBytes(in.DeliveredBytes), in.AlreadyPresent, in.Conflicts, in.Failures, in.IntegrityFailures)
		if in.Orphans > 0 {
			fmt.Fprintf(w, "  ! %d unknown file(s) in %s/.uploady/commit need manual attention\n", in.Orphans, in.Source)
		}
		if len(in.Transfers) > 0 {
			fmt.Fprintln(w, "  transfers:")
			tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
			for _, tr := range in.Transfers {
				fmt.Fprintf(tw, "    %s\t%s\t%s\t%d%%\t%s/s\n", tr.File, humanBytes(tr.Size), tr.Stage, tr.Percent, humanBytes(int64(tr.SpeedBps)))
			}
			tw.Flush()
		}
		if len(in.Errors) > 0 {
			fmt.Fprintln(w, "  errors:")
			for _, fe := range in.Errors {
				next := ""
				if fe.NextRetry != nil {
					next = fmt.Sprintf(", next retry in %s", time.Until(*fe.NextRetry).Round(time.Second))
				}
				held := ""
				if fe.Held {
					held = " HELD"
				}
				fmt.Fprintf(w, "    %s [%s%s, attempt %d%s]: %s\n", fe.File, fe.Class, held, fe.Attempts, next, fe.Error)
			}
		}
	}
}

func cmdHistory(args []string, stdout, stderr io.Writer) int {
	fs, cfgPath := flags("history", stderr, "Show recently completed transfers of the running service.")
	asJSON := fs.Bool("json", false, "print JSON")
	limit := fs.Int("limit", 20, "number of transfers to show")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	cfg, ok := loadConfig(*cfgPath, stderr)
	if !ok {
		return exitError
	}
	var out struct {
		Transfers []journal.Record `json:"transfers"`
	}
	if _, err := api.NewClient(cfg.Service.StatusSocket).Get(fmt.Sprintf("/v1/history?limit=%d", *limit), &out); err != nil {
		fmt.Fprintf(stderr, "uploady: %v\n", err)
		return exitError
	}
	if *asJSON {
		writeJSON(stdout, out)
		return exitOK
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "COMPLETED\tINBOX\tFILE\tSIZE\tDESTINATION NAME\tVERIFIED BY\tNOTE")
	for _, rec := range out.Transfers {
		var notes []string
		if rec.Existing {
			notes = append(notes, "already present")
		}
		if rec.Conflict {
			notes = append(notes, "conflict copy")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", rec.CompletedAt.Local().Format("2006-01-02 15:04:05"),
			rec.Inbox, rec.Rel, humanBytes(rec.Size), rec.DestName, rec.VerifyMethod, strings.Join(notes, ", "))
	}
	tw.Flush()
	return exitOK
}

func cmdPost(args []string, stdout, stderr io.Writer, name, path string) int {
	fs, cfgPath := flags(name, stderr, "Send a request to the running service.")
	inbox := fs.String("inbox", "", "only this inbox `name`")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	cfg, ok := loadConfig(*cfgPath, stderr)
	if !ok {
		return exitError
	}
	query := url.Values{}
	if *inbox != "" {
		query.Set("inbox", *inbox)
	}
	var out map[string]any
	status, err := api.NewClient(cfg.Service.StatusSocket).Post(path, query, &out)
	if err != nil {
		fmt.Fprintf(stderr, "uploady: %v\n", err)
		return exitError
	}
	if status >= 300 {
		fmt.Fprintf(stderr, "uploady: %v\n", out["error"])
		return exitError
	}
	if n, ok := out["files"]; ok {
		fmt.Fprintf(stdout, "%v (%v file(s))\n", out["result"], n)
	} else {
		fmt.Fprintln(stdout, out["result"])
	}
	return exitOK
}

// cmdPaths prints, as JSON, where the service keeps its files. Front ends
// use it to find the socket of the service without parsing the
// configuration themselves.
func cmdPaths(args []string, stdout, stderr io.Writer) int {
	fs, cfgPath := flags("paths", stderr, "Print the locations the service uses, as JSON.")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	path := *cfgPath
	if path == "" {
		path = config.DefaultPath()
	}
	out := map[string]string{"config": path}
	cfg, err := config.Load(path)
	if err != nil {
		// Without a readable configuration the defaults apply.
		cfg = config.Default()
		if stateDir, dirErr := config.DefaultStateDir(); dirErr == nil {
			cfg.Service.StateDir = stateDir
			cfg.Service.StatusSocket = filepath.Join(stateDir, "uploady.sock")
		}
		out["config_error"] = err.Error()
	}
	out["state_dir"] = cfg.Service.StateDir
	out["socket"] = cfg.Service.StatusSocket
	out["journal"] = app.JournalPath(cfg)
	writeJSON(stdout, out)
	return exitOK
}

// cmdAPI sends one request to the API of the running service and prints
// the response. Everything the service can do is reachable this way.
func cmdAPI(args []string, stdout, stderr io.Writer, stdin io.Reader) int {
	fs, cfgPath := flags("api", stderr, `Call the API of the running service over its unix socket.

  uploady api /v1/inboxes
  uploady api /v1/inboxes '{"source": "~/Scans", "destination": "nas:share/scans"}'
  uploady api -X DELETE /v1/inboxes/scans
  uploady api -X PATCH /v1/settings '{"bwlimit": "2M"}'

A request with a body is sent as POST unless -X says otherwise; "-" reads the
body from standard input. Exits 1 if the service answers with an error.
The endpoints are listed in docs/API.md.`)
	method := fs.String("X", "", "HTTP `method` (default GET, or POST with a body)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		fs.Usage()
		return exitUsage
	}
	cfg, ok := loadConfig(*cfgPath, stderr)
	if !ok {
		return exitError
	}
	var body []byte
	if fs.NArg() == 2 {
		body = []byte(fs.Arg(1))
		if fs.Arg(1) == "-" {
			var err error
			if body, err = io.ReadAll(stdin); err != nil {
				fmt.Fprintf(stderr, "uploady: %v\n", err)
				return exitError
			}
		}
	}
	if *method == "" {
		*method = "GET"
		if body != nil {
			*method = "POST"
		}
	}
	status, response, err := api.NewClient(cfg.Service.StatusSocket).Raw(strings.ToUpper(*method), fs.Arg(0), body)
	if err != nil {
		fmt.Fprintf(stderr, "uploady: %v\n", err)
		return exitError
	}
	_, _ = stdout.Write(response)
	if status >= 400 {
		return exitError
	}
	return exitOK
}

func cmdVersion(stdout io.Writer) int {
	fmt.Fprintf(stdout, "uploady %s (%s, %s/%s)\n", engine.Version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(stdout, "  storage backends: %s\n", remote.Backends)
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			switch dep.Path {
			case "github.com/rclone/rclone", "github.com/syncthing/notify", "go.etcd.io/bbolt":
				fmt.Fprintf(stdout, "  %s %s\n", dep.Path, dep.Version)
			}
		}
	}
	fmt.Fprintln(stdout, "  watcher and event aggregation adapted from Syncthing v2.2.0 (MPL-2.0)")
	return exitOK
}

func quietLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

func redactDest(dest string) string {
	return redact.Remote(dest)
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
