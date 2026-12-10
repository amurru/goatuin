package main

// SIGHUP hot reload (blueprint P3-08, 3.8/D22). The reload itself is the shared
// internal/config path (Load -> Validate -> refuse restart-only -> summary);
// this file owns the process wiring: rebuild the instance with the same
// composition options as boot, swap the HTTP surface's snapshot atomically,
// and log the summary. SIGTERM/SIGINT stay with httpapi.Serve's graceful drain.

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"syscall"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/httpapi"
	webtransport "github.com/amurru/goatuin/internal/httpapi/transport"
	"github.com/amurru/goatuin/internal/instance"
	"github.com/amurru/goatuin/internal/observability"
)

// instanceOptions is the composition option set shared by boot and reload: the
// same observer, metrics registry, web transport, and provider logger, so a
// reloaded generation behaves exactly like a booted one. The inspector
// recorder is not wired at boot yet (P3-06); when it lands it joins this list
// and both paths pick it up.
func instanceOptions(logger *observability.Logger, metrics *observability.Metrics) []instance.Option {
	return []instance.Option{
		instance.WithObserver(instance.ObserverFromLogger(logger)),
		instance.WithMetrics(metrics),
		instance.WithWebTransport(webtransport.New()),
		instance.WithProviderLogger(logger.Slog()),
	}
}

// reloader applies validated configuration changes to the running server.
type reloader struct {
	path       string
	server     *httpapi.Server
	logger     *observability.Logger
	metrics    *observability.Metrics
	optionsFor func(*appconfig.Config) []instance.Option
	// onApplied runs after a reload's snapshot swap succeeded, for live state
	// the server snapshot does not own (the admin session TTL). Nil is fine.
	onApplied func(*appconfig.Config)
}

// newReloader builds the SIGHUP (and later P3-07 admin-editor) reload hook.
// optionsFor is the same composition source the boot path uses, so a reloaded
// generation keeps every boot-time option (inspector recorder included) and
// resolves config-dependent ones from the new configuration.
func newReloader(path string, server *httpapi.Server, logger *observability.Logger, metrics *observability.Metrics, optionsFor func(*appconfig.Config) []instance.Option) *reloader {
	return &reloader{path: path, server: server, logger: logger, metrics: metrics, optionsFor: optionsFor}
}

// listen installs the SIGHUP handler and reloads until ctx is done. SIGHUP only
// ever triggers a reload; it never terminates the process while registered.
func (r *reloader) listen(ctx context.Context) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	defer signal.Stop(signals)

	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
			r.reload()
		}
	}
}

// reload runs one validated reload and returns its result for callers that
// report it (the admin editor); the SIGHUP loop ignores both values. On a
// validation error the running generation keeps serving untouched (readyz
// stays green) and the exact operator-facing validation message is logged. On
// success the new instance is composed and the snapshot is swapped atomically:
// in-flight turns keep the generation they captured at admission (3.10), the
// next request gets the new one. Restart-only keys are refused by the shared
// reload path and logged one warning per key with the exact 3.8/D22 text.
func (r *reloader) reload() (*appconfig.ReloadResult, error) {
	current := r.server.Current()
	result, err := appconfig.Reload(r.path, current.Config)
	if err != nil {
		r.logger.Error("[server] config reload failed; keeping the running configuration", "error", err)
		return nil, err
	}

	build := instance.FromConfig(result.Config, r.optionsFor(result.Config)...)
	if err := r.server.Apply(httpapi.Snapshot{Config: result.Config, Instance: build}); err != nil {
		r.logger.Error("[server] config reload could not be applied; keeping the running configuration", "error", err)
		return nil, err
	}

	// The new generation is serving: only now mutate process-wide state, so a
	// failed Apply cannot leave the level, scrub set, or session TTL changed
	// under a "keeping the running configuration" message.
	if r.onApplied != nil {
		r.onApplied(result.Config)
	}
	// Update the shared DEV-4 scrubber before the new configuration is logged
	// against, so a rotated secret is redacted from its first record.
	if scrubber := r.logger.Scrubber(); scrubber != nil {
		scrubber.SetSecrets(secretValues(result.Config))
	}
	// The log level is live (D22): the handler shares a LevelVar with every
	// child logger. Format is fixed at boot - the handler type cannot change
	// without a restart - so it is reported as pending restart instead.
	if err := r.logger.SetLevel(result.Config.Log.Level); err != nil {
		r.logger.Error("[server] invalid log level in reloaded configuration; keeping the running level", "error", err)
	}
	for _, key := range result.Summary.PendingRestartOnly {
		if key == "log.format" {
			r.logger.Warn("[server] log format changed but was not applied; restart required")
			continue
		}
		r.logger.Warn(appconfig.RestartOnlyWarning(key))
	}
	r.logger.Info("[server] configuration reloaded",
		"source", result.Config.SourcePath,
		"models_added", joinOrNone(result.Summary.ModelsAdded),
		"models_removed", joinOrNone(result.Summary.ModelsRemoved),
		"live_changes", joinOrNone(result.Summary.LiveChanges),
		"pending_restart_only", joinOrNone(result.Summary.PendingRestartOnly),
	)
	return result, nil
}

// serveWithReload runs the HTTP lifecycle with SIGHUP hot reload installed.
func serveWithReload(hotReload *reloader, lifecycle *httpapi.Serve) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hotReload.listen(ctx)
	return lifecycle.Serve(ctx)
}

// joinOrNone renders a summary list as one log value.
func joinOrNone(values []string) string {
	if len(values) == 0 {
		return "none"
	}
	return strings.Join(values, ",")
}
