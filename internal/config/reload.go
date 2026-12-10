package config

import (
	"fmt"
	"reflect"
)

// This file is the shared reload path (blueprint 3.8/P3-08): SIGHUP and the
// admin config editor both run Load -> Validate -> Swap through Reload, so
// neither can apply an unvalidated file and both refuse restart-only changes
// the same way. The caller owns the swap and the logging (internal/config has
// no logger dependency); Reload returns what changed so the caller can report
// it and keep in-flight requests on their captured snapshot (3.10).

// ReloadSummary is the operator-facing description of one applied reload. It
// never carries a secret value: keys are named, never rendered.
type ReloadSummary struct {
	// ModelsAdded and ModelsRemoved are the model aliases added to or removed
	// from the catalog, in configuration order.
	ModelsAdded   []string
	ModelsRemoved []string
	// LiveChanges names every live-reloadable key whose value changed. A model
	// entry that kept its alias but changed any field is reported as
	// "models.<alias>".
	LiveChanges []string
	// PendingRestartOnly names the keys whose configured value was refused: the
	// running value was kept (3.8/D22), plus log.format because the slog
	// handler type is fixed at boot. The same list is exposed on
	// Config.RestartOnlyChanged for the dashboard's restart-required indicator
	// (P3-05).
	PendingRestartOnly []string
}

// ReloadResult is one successful reload: the effective configuration, with
// refused restart-only values reverted to the running ones, and its summary.
type ReloadResult struct {
	Config  *Config
	Summary ReloadSummary
}

// RestartOnlyWarning renders the exact operator warning for one refused key
// (blueprint 3.8/D22). The text is part of the operator contract.
func RestartOnlyWarning(key string) string {
	return fmt.Sprintf("restart-only key %q changed but was not applied; restart required", key)
}

// Reload loads and validates path against the running snapshot (current may be
// nil on a first load). On error the running configuration must keep serving:
// nothing is returned and the caller logs the error. On success every live key
// applies, while a changed restart-only key (port, db_path, admin.enabled,
// admin.prefix) is refused: the old value is kept and named in
// Summary.PendingRestartOnly, one entry per key.
func Reload(path string, current *Config) (*ReloadResult, error) {
	next, err := LoadWithBase(path, current)
	if err != nil {
		return nil, err
	}

	pending := append([]string(nil), next.RestartOnlyChanged...)
	summary := summarizeReload(current, next)
	if current != nil {
		refuseRestartOnly(next, current, pending)
	}
	summary.PendingRestartOnly = pending

	return &ReloadResult{Config: next, Summary: summary}, nil
}

// refuseRestartOnly restores the running value for every pending restart-only
// key. RestartOnlyChanged deliberately stays populated: it is the pending list
// the dashboard reads until the process restarts.
func refuseRestartOnly(next, current *Config, pending []string) {
	for _, key := range pending {
		switch key {
		case "port":
			next.Port = current.Port
		case "db_path":
			next.DBPath = current.DBPath
		case "admin.enabled":
			next.Admin.Enabled = current.Admin.Enabled
		case "admin.prefix":
			next.Admin.Prefix = current.Admin.Prefix
		case "log.format":
			// The handler encoding is fixed once the logger exists; keep the
			// running value so the pending indicator survives until restart.
			next.Log.Format = current.Log.Format
		}
	}
}

// summarizeReload diffs the candidate against the running snapshot. current may
// be nil: every model is then reported as added.
func summarizeReload(current, next *Config) ReloadSummary {
	summary := ReloadSummary{}
	if current == nil {
		for _, model := range next.Models {
			summary.ModelsAdded = append(summary.ModelsAdded, model.Alias)
		}
		return summary
	}

	previous := make(map[string]Model, len(current.Models))
	for _, model := range current.Models {
		previous[model.Alias] = model
	}
	nextModels := make(map[string]Model, len(next.Models))
	for _, model := range next.Models {
		nextModels[model.Alias] = model
	}

	for _, model := range current.Models {
		if _, ok := nextModels[model.Alias]; !ok {
			summary.ModelsRemoved = append(summary.ModelsRemoved, model.Alias)
		}
	}

	summary.LiveChanges = liveChangeKeys(current, next)
	for _, model := range next.Models {
		before, ok := previous[model.Alias]
		switch {
		case !ok:
			summary.ModelsAdded = append(summary.ModelsAdded, model.Alias)
		case !reflect.DeepEqual(before, model):
			summary.LiveChanges = append(summary.LiveChanges, "models."+model.Alias)
		}
	}
	return summary
}

// liveChangeKeys reports the changed keys that take effect without a restart,
// in a fixed order. Restart-only keys are intentionally absent (they are
// reported as pending instead). Secrets are compared by resolved value so a
// rotated env/cmd secret is reported as an api_key/auth_token change.
func liveChangeKeys(current, next *Config) []string {
	changes := make([]string, 0, 8)
	record := func(key string, changed bool) {
		if changed {
			changes = append(changes, key)
		}
	}

	record("endpoint", current.Endpoint != next.Endpoint)
	record("default_model", current.DefaultModel != next.DefaultModel)
	record("api_key", !reflect.DeepEqual(current.APIKey, next.APIKey))
	record("request", !reflect.DeepEqual(current.Request, next.Request))
	record("web_tools", !reflect.DeepEqual(current.WebTools, next.WebTools))
	record("prompt_fn", current.PromptFn != next.PromptFn)
	record("dev_mode", current.DevMode != next.DevMode)
	record("safety_prompt", current.SafetyPrompt != next.SafetyPrompt)
	record("extra_guidance", !reflect.DeepEqual(current.ExtraGuidance, next.ExtraGuidance))
	record("keepalive_seconds", current.KeepaliveSeconds != next.KeepaliveSeconds)
	record("auth_token", !reflect.DeepEqual(current.AuthToken, next.AuthToken))
	record("admin.session_ttl_hours", current.Admin.SessionTTLHours != next.Admin.SessionTTLHours)
	record("inspector", current.Inspector != next.Inspector)
	// log.format is not listed here: it cannot be applied at runtime, so it is
	// reported as pending restart instead (RestartOnlyChanges).
	record("log.level", current.Log.Level != next.Log.Level)
	record("request_body_limit_mb", current.RequestBodyLimitMB != next.RequestBodyLimitMB)
	return changes
}
