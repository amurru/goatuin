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

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/domain/config"
	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/domain/prompt"
	"github.com/amurru/goatuin/internal/engine/driver"
	"github.com/amurru/goatuin/internal/httpapi"
	webtransport "github.com/amurru/goatuin/internal/httpapi/transport"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// version is the build identity reported as goatuin_build_info{version}.
// Release builds set it with -ldflags "-X main.version=<tag>" (release flags
// belong to P4-03); development builds report "devel".
var version = "devel"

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
	fs := flag.NewFlagSet("goatuin", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", "", "path to the TOML configuration file")
	dumpPromptPath := fs.String("dump-prompt", "", "path to a request JSON file; print its system prompt and turn-context block and exit")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: goatuin -config <path>")
		fmt.Fprintln(stderr, "       goatuin -dump-prompt <request.json>")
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
// 1. SIGHUP reload is deferred to P3-08; Serve handles SIGINT/SIGTERM only.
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

	build := instance.FromConfig(cfg,
		instance.WithObserver(instance.ObserverFromLogger(logger)),
		instance.WithMetrics(metrics),
		instance.WithWebTransport(webtransport.New()),
		instance.WithProviderLogger(logger.Slog()),
	)

	// A nil client selects the P1-12 guarded transport (dial-time egress guard,
	// no redirects, no environment proxies).
	runner := driver.New(nil, driver.WithKeepaliveSeconds(cfg.KeepaliveSeconds))

	surface, err := httpapi.New(httpapi.Options{
		SnapshotSource: httpapi.NewStaticSource(httpapi.Snapshot{Config: cfg, Instance: build}),
		Logger:         logger,
		Chat:           httpapi.NewController(runner, logger),
		Models:         httpapi.NewModels(),
		Metrics:        metrics,
	})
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

	return lifecycle.Serve(context.Background())
}

// secretValues collects every resolved secret so the shared DEV-4 scrubber
// redacts the config values the reference would otherwise log. Empty values are
// ignored by the scrubber.
func secretValues(cfg *appconfig.Config) []string {
	secrets := []string{
		cfg.APIKey.Value(),
		cfg.AuthToken.Value(),
		cfg.WebTools.BraveAPIKey.Value(),
		cfg.WebTools.FirecrawlAPIKey.Value(),
	}
	for index := range cfg.Models {
		secrets = append(secrets, cfg.Models[index].APIKey.Value())
	}
	return secrets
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
