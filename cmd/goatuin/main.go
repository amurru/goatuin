// Command goatuin is a Go reimplementation of the Atuin AI server.
//
// This entry point is a flag/config/signal shim: it loads the TOML
// configuration, composes the serving stack, and hands the lifecycle to
// internal/httpapi. It also offers a -dump-prompt debug subcommand that renders
// the exact system prompt and turn-context block for a request file. net/http
// stays out of this package (blueprint 3.2); the server lifecycle lives in
// httpapi.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/amurru/goatuin/internal/admin"
	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/domain/config"
	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/domain/prompt"
	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/httpapi"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
	"github.com/amurru/goatuin/internal/observability/inspector"
	"github.com/amurru/goatuin/internal/store"
	"github.com/amurru/goatuin/internal/store/sqlite"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// version is the build identity reported as goatuin_build_info{version} and on
// the admin dashboard. Release and container builds set it with
// -ldflags "-X main.version=<tag>"; development builds report "devel".
var version = "devel"

// revision is the VCS revision shown on the admin dashboard. Builds set it
// with -ldflags "-X main.revision=<sha>"; when empty the dashboard falls back
// to the VCS stamp Go embeds in the binary (present for local git builds).
var revision = ""

// run parses arguments and returns the process exit code. It is split out from
// main so the CLI contract can be tested without spawning a process.
func run(args []string, stdout, stderr io.Writer) int {
	return runWithClock(args, stdout, stderr, func() time.Time {
		return time.Now().UTC()
	})
}

// runWithClock is run with an injectable clock so the -dump-prompt turn-context
// date is deterministic in tests.
func runWithClock(args []string, stdout, stderr io.Writer, now func() time.Time) int {
	return runWithInput(args, os.Stdin, stdout, stderr, now)
}

// runWithInput adds an injectable stdin on top of runWithClock so the `admin`
// subcommands' password prompt is testable. `goatuin admin ...` dispatches to
// admincli.go; everything else is the flag/config shim.
func runWithInput(args []string, stdin io.Reader, stdout, stderr io.Writer, now func() time.Time) int {
	if len(args) > 0 && args[0] == "admin" {
		return runAdmin(args[1:], stdin, stdout, stderr)
	}

	fs := flag.NewFlagSet("goatuin", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", "", "path to the TOML configuration file")
	dumpPromptPath := fs.String("dump-prompt", "", "path to a request JSON file; print its system prompt and turn-context block and exit")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: goatuin -config <path>")
		fmt.Fprintln(stderr, "       goatuin -dump-prompt <request.json>")
		fmt.Fprintln(stderr, "       goatuin admin adduser|passwd -db <path> -user <name>")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Flags:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *dumpPromptPath != "" {
		if err := dumpPrompt(*dumpPromptPath, stdout, now()); err != nil {
			fmt.Fprintf(stderr, "goatuin: -dump-prompt: %v\n", err)
			return 1
		}
		return 0
	}

	if *configPath == "" {
		fmt.Fprintln(stderr, "goatuin: -config is required")
		fs.Usage()
		return 2
	}

	if err := serve(*configPath, stderr); err != nil {
		fmt.Fprintf(stderr, "goatuin: %v\n", err)
		return 1
	}
	return 0
}

// serve loads the configuration and runs the HTTP server until it is
// interrupted. It is the production boot path: config load, observability with
// every resolved secret in the scrubber, instance composition, driver,
// controller/models handlers, and the httpapi lifecycle. Configuration and
// composition errors are returned to the caller, which reports them and exits
// 1. SIGHUP hot reload is installed by serveWithReload (P3-08); SIGINT/SIGTERM
// stay with Serve's graceful drain.
func serve(path string, stderr io.Writer) error {
	cfg, err := appconfig.Load(path)
	if err != nil {
		return err
	}

	logger, err := observability.New(observability.Config{
		Level:   cfg.Log.Level,
		Format:  observability.Format(cfg.Log.Format),
		Output:  stderr,
		Secrets: secretValues(cfg),
	})
	if err != nil {
		return err
	}

	// The metrics registry is process-wide and feeds both the /metrics
	// exposition and the per-turn observer. MetricsAuth is deliberately nil:
	// the P2 wiring denies every scrape with a 302 to admin login until P3
	// supplies an admin session checker (blueprint 3.9).
	metrics := observability.NewMetrics(observability.MetricsOptions{Version: version})

	// Persistence: a migrated SQLite store when db_path is set, NoopStore
	// otherwise (CLI-only mode, admin disabled). The store is closed on every
	// exit path; retention sweeps at boot and daily while the server runs.
	st, err := openStore(cfg.DBPath, metrics)
	if err != nil {
		return err
	}
	defer st.Close()
	if retainer, ok := st.(store.Retainer); ok && cfg.DBPath != "" {
		retentionCtx, stopRetention := context.WithCancel(context.Background())
		defer stopRetention()
		go store.RunRetention(retentionCtx, retainer, store.DefaultRetentionPolicy(), logger.Slog(), store.RetentionInterval)
	}

	// The inspector ring is process-wide: one in-memory view of the last 200
	// requests shared by every request and by every reloaded generation. Only
	// the DB leg is per request, and it is queued (1024 slots, drop-oldest,
	// D20) so a stalled store can never grow memory behind a live turn.
	var ring *inspector.Ring
	if cfg.DBPath != "" {
		ring = inspector.NewRing(inspector.Options{
			Metrics:  metrics,
			Scrubber: logger.Scrubber(),
			Logger:   logger.Slog(),
		})
		defer ring.Close()
	}

	// optionsFor is the single composition source for boot and SIGHUP reload:
	// a reloaded generation must keep the inspector recorder and must read the
	// *new* config's inspector policy, not the boot one.
	optionsFor := func(next *appconfig.Config) []instance.Option {
		opts := instanceOptions(logger, metrics)
		if next.DBPath != "" {
			// One recorder per request: the 3.11 events after RequestReceived
			// carry no request identity, so a shared recorder could not
			// correlate concurrent requests. The controller's buffered
			// recorder is the queue; this consumer writes synchronously and
			// best-effort.
			opts = append(opts, instance.WithRecorderFactory(func() instance.TurnRecorder {
				persistence := store.NewRequestRecorder(st, store.RecorderOptions{
					Content:         next.Inspector.Content,
					MaxPayloadBytes: next.Inspector.MaxPayloadBytes,
					Logger:          logger.Slog(),
				})
				if ring == nil {
					return persistence
				}
				// The ring is filled synchronously on the turn path; the
				// persistence leg goes through its bounded queue.
				return ring.Recorder(persistence, inspector.CaptureOptions{
					Content:         next.Inspector.Content,
					MaxPayloadBytes: next.Inspector.MaxPayloadBytes,
				})
			}))
		}
		return opts
	}
	build := instance.FromConfig(cfg, optionsFor(cfg)...)
	// A nil client selects the P1-12 guarded transport (dial-time egress guard,
	// no redirects, no environment proxies).
	runner := driver.New(nil, driver.WithKeepaliveSeconds(cfg.KeepaliveSeconds))
	// One controller serves both surfaces: the CLI route and the admin
	// playground run the same turn orchestration.
	controller := httpapi.NewController(runner, logger)

	// One reloadable generation source feeds the CLI surface, the admin pages,
	// and SIGHUP: the admin app reads the current config through the same
	// atomic snapshot the request shell captures.
	source := httpapi.NewAtomicSource(httpapi.Snapshot{Config: cfg, Instance: build})

	adminPrefix := admin.NormalizePrefix(cfg.Admin.Prefix)
	var hotReload *reloader
	var adminApp *admin.App
	if cfg.Admin.Enabled {
		adminApp, err = admin.NewApp(admin.AppOptions{
			Store:      st,
			Prefix:     adminPrefix,
			SessionTTL: time.Duration(cfg.Admin.SessionTTLHours) * time.Hour,
			Config:     func() *appconfig.Config { return source.Current().Config },
			Logger:     logger.Slog(),
			Version:    version,
			Revision:   revision,
			Inspector:  ring,
			// The editor's save path is the SIGHUP path: same validation,
			// same restart-only refusal, same atomic snapshot swap. The
			// reloader is built after the HTTP surface exists, so the
			// closure reads it then (requests can only arrive later).
			Reload: func() (*appconfig.ReloadResult, error) {
				if hotReload == nil {
					return nil, fmt.Errorf("reload is not available")
				}
				return hotReload.reload()
			},
			// The playground runs turns through the CLI controller with the
			// request scope the composition root owns (the admin app cannot
			// build it: net/http stays out of this package).
			Chat:     controller,
			Snapshot: source.Current,
		})
		if err != nil {
			return err
		}
	}

	surfaceOptions := httpapi.Options{
		SnapshotSource: source,
		Logger:         logger,
		Chat:           controller,
		Models:         httpapi.NewModels(),
		Metrics:        metrics,
	}
	if adminApp != nil {
		surfaceOptions.Admin = adminApp
		surfaceOptions.AdminPrefix = adminPrefix
		// /metrics is admin-session-only, always (3.9/OQ-2); the shell owns
		// the session cookie check.
		surfaceOptions.MetricsAuth = adminApp.Authenticate
	}
	surface, err := httpapi.New(surfaceOptions)
	if err != nil {
		return err
	}

	lifecycle, err := httpapi.NewServe(httpapi.ServeOptions{
		Server: surface,
		Port:   cfg.Port,
		Logger: logger,
	})
	if err != nil {
		return err
	}

	hotReload = newReloader(path, surface, logger, metrics, optionsFor)
	// admin.session_ttl_hours is live (D22): the session manager reads its TTL
	// atomically, so the reload path updates it after the snapshot swap.
	if adminApp != nil {
		hotReload.onApplied = func(next *appconfig.Config) {
			adminApp.SetSessionTTL(time.Duration(next.Admin.SessionTTLHours) * time.Hour)
		}
	}
	return serveWithReload(hotReload, lifecycle)
}

// openStore builds the persistence layer for the boot path: a migrated SQLite
// store when db_path is configured, NoopStore (CLI-only mode, admin disabled)
// otherwise. Migrations are idempotent, so a second boot is a no-op.
func openStore(dbPath string, metrics *observability.Metrics) (store.Store, error) {
	if dbPath == "" {
		return store.NewNoop(), nil
	}
	sqliteStore, err := sqlite.Open(dbPath, sqlite.WithMetrics(metrics))
	if err != nil {
		return nil, err
	}
	if err := sqliteStore.Migrate(); err != nil {
		_ = sqliteStore.Close()
		return nil, fmt.Errorf("migrate %q: %w", dbPath, err)
	}
	return sqliteStore, nil
}

// secretValues collects every resolved secret plus the D15 literal-header
// heuristic hits so the shared DEV-4 scrubber redacts the config values the
// reference would otherwise log. Empty values are ignored by the scrubber.
func secretValues(cfg *appconfig.Config) []string {
	values := appconfig.ResolvedSecretValues(cfg)
	return append(values, appconfig.HeaderHeuristicValues(cfg)...)
}

// dumpPrompt reads a POST /api/cli/chat request body, builds the system prompt
// with the same pure packages the controller will use (config.FromParams +
// prompt.Select), then the turn-context block (prompt.TurnContext), and writes
// them to stdout. The system prompt is emitted verbatim (byte-identical to the
// prompt goldens); the turn-context block follows it, and one trailing newline
// terminates the output.
func dumpPrompt(path string, stdout io.Writer, now time.Time) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	var params any
	if err := json.Unmarshal(data, &params); err != nil {
		return fmt.Errorf("decode %q: %w", path, err)
	}

	cfg := config.FromParams(params, models.Catalog{})
	var rawContext any
	if object, ok := params.(map[string]any); ok {
		rawContext = object["context"]
	}
	context := prompt.DecodeContext(rawContext)
	host := prompt.Host{}

	systemPrompt := prompt.Select(context, cfg, host)
	turnContext := prompt.TurnContext(context, prompt.FormatDate(now))

	var out bytes.Buffer
	out.WriteString(systemPrompt)
	out.WriteString(turnContext)
	out.WriteString("\n")
	_, err = stdout.Write(out.Bytes())
	return err
}
