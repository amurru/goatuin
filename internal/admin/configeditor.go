package admin

// Config editor (P3-07, decision D15): view, validate, and atomically save the
// TOML configuration from the admin UI.
//
// The editor is a text editor, never a parse/rewrite cycle: internal/config
// masks inline secret values as «secret:N» spans and restores the original
// bytes on save, so comments, unknown keys, and ordering survive byte-for-byte.
// Validation is the full loader (LoadBytes) on the restored text before any
// disk write; a rejected document leaves the file untouched. A successful save
// is a temp file in the same directory, fsync, rename over the target, and
// then the same reload path SIGHUP uses (injected as AppOptions.Reload), whose
// result is reported on the page.

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/store"
)

const (
	// configEditorMaxBytes bounds the submitted TOML text. The route itself
	// keeps D21's 2 MiB cap; the editor text within it is separately bounded
	// (3.9/DEV-3).
	configEditorMaxBytes = 1 << 20
	// configTextareaName and configFingerprintField are the form field names
	// the template renders and this file reads.
	configTextareaName     = "config"
	configFingerprintField = "fingerprint"
)

// renameConfigFile is the test seam for the crash-safety acceptance test: a
// failure between the temp write and the rename must leave the original file
// intact and no temp file behind.
var renameConfigFile = os.Rename

// getConfig renders the masked editor for the current configuration file.
func (app *App) getConfig(writer http.ResponseWriter, request *http.Request, session store.AdminSession) {
	data, err := app.baseData(request, session, "Configuration")
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	app.fillConfigData(&data)
	app.fillEditor(&data)
	app.render(writer, request, http.StatusOK, "config", data)
}

// postConfig validates and atomically saves the edited text, then runs the
// shared reload path. The session CSRF pair was already checked by
// requireSession; the body cap (D21, 2 MiB) by capBody.
func (app *App) postConfig(writer http.ResponseWriter, request *http.Request, session store.AdminSession) {
	data, err := app.baseData(request, session, "Configuration")
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	app.fillConfigData(&data)

	submitted := request.PostFormValue(configTextareaName)
	fingerprint := request.PostFormValue(configFingerprintField)
	// Keep the operator's text in the textarea when anything below rejects it.
	data.ConfigText = submitted
	data.ConfigFingerprint = fingerprint

	cfg := app.currentConfig()
	if cfg == nil || cfg.SourcePath == "" {
		data.Message = "No configuration source path is available; editing is unavailable."
		app.render(writer, request, http.StatusOK, "config", data)
		return
	}
	if len(submitted) > configEditorMaxBytes {
		app.renderError(writer, request, http.StatusRequestEntityTooLarge,
			"Request too large",
			fmt.Sprintf("The configuration text is limited to %d MiB.", configEditorMaxBytes/(1<<20)))
		return
	}

	raw, err := os.ReadFile(cfg.SourcePath)
	if err != nil {
		data.Error = fmt.Sprintf("Could not read the configuration file: %v", err)
		app.render(writer, request, http.StatusOK, "config", data)
		return
	}
	baseline := appconfig.MaskSecrets(raw, appconfig.ResolvedSecretValues(cfg))
	if fingerprint != baseline.Fingerprint {
		data.Error = "The configuration file or its resolved secrets changed since this form was loaded. Reload the page and reapply your changes."
		data.ConfigText = baseline.Text
		data.ConfigFingerprint = baseline.Fingerprint
		app.render(writer, request, http.StatusOK, "config", data)
		return
	}

	restored, err := appconfig.RestoreSecrets(submitted, baseline)
	if err != nil {
		data.Error = err.Error()
		app.render(writer, request, http.StatusOK, "config", data)
		return
	}

	next, err := appconfig.LoadBytes(restored)
	if err != nil {
		data.Error = appconfig.DescribeError(restored, err)
		app.render(writer, request, http.StatusOK, "config", data)
		return
	}
	data.ConfigWarnings = appconfig.HeaderWarnings(next)

	if err := writeConfigAtomic(cfg.SourcePath, restored); err != nil {
		data.Error = fmt.Sprintf("Could not write the configuration file: %v", err)
		app.render(writer, request, http.StatusOK, "config", data)
		return
	}

	if app.reload == nil {
		data.Message = "Configuration saved. Reload is not wired in this deployment; restart to apply it."
	} else if result, err := app.reload(); err != nil {
		data.Error = fmt.Sprintf("The configuration was saved but the reload was refused; the running configuration is unchanged: %v", err)
	} else {
		data.Message = reloadMessage(result)
	}

	// The file and possibly the resolved secrets changed: rebuild the masked
	// document so the next edit starts from the saved state.
	app.refreshEditor(&data)
	app.render(writer, request, http.StatusOK, "config", data)
}

// fillEditor masks the current configuration file into the editor fields. It
// never renders a secret: only «secret:N» placeholders leave internal/config.
func (app *App) fillEditor(data *pageData) {
	cfg := app.currentConfig()
	switch {
	case cfg == nil:
		data.Message = "No configuration is loaded; editing is unavailable."
		return
	case cfg.SourcePath == "":
		data.Message = "This deployment has no configuration source path; editing is unavailable."
		return
	}
	app.refreshEditor(data)
}

// refreshEditor replaces the textarea with a fresh masked document. Messages
// and errors already on data are kept.
func (app *App) refreshEditor(data *pageData) {
	cfg := app.currentConfig()
	if cfg == nil || cfg.SourcePath == "" {
		return
	}
	raw, err := os.ReadFile(cfg.SourcePath)
	if err != nil {
		data.Error = fmt.Sprintf("Could not read the configuration file: %v", err)
		return
	}
	document := appconfig.MaskSecrets(raw, appconfig.ResolvedSecretValues(cfg))
	data.ConfigText = document.Text
	data.ConfigFingerprint = document.Fingerprint
}

// reloadMessage summarizes one applied reload for the editor result page.
func reloadMessage(result *appconfig.ReloadResult) string {
	if result == nil {
		return "Configuration saved and reloaded."
	}
	summary := result.Summary
	return fmt.Sprintf(
		"Configuration saved and reloaded. Models added: %s. Models removed: %s. Live changes: %s. Restart required: %s.",
		listOrNone(summary.ModelsAdded),
		listOrNone(summary.ModelsRemoved),
		listOrNone(summary.LiveChanges),
		listOrNone(summary.PendingRestartOnly),
	)
}

// listOrNone renders a summary list.
func listOrNone(values []string) string {
	if len(values) == 0 {
		return "none"
	}
	return strings.Join(values, ", ")
}

// writeConfigAtomic replaces path with data through a temp file in the same
// directory: write, fsync, rename over the target, then fsync the directory so
// the rename itself survives a crash. A failure at any step leaves the
// original file untouched and removes the temp file.
func writeConfigAtomic(path string, data []byte) (err error) {
	perm := os.FileMode(0o600)
	if info, statErr := os.Stat(path); statErr == nil {
		perm = info.Mode().Perm()
	}
	directory := filepath.Dir(path)

	temp, err := os.CreateTemp(directory, ".goatuin-config-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tempPath := temp.Name()
	defer func() {
		if err != nil {
			_ = temp.Close()
			_ = os.Remove(tempPath)
		}
	}()

	if _, err = temp.Write(data); err != nil {
		return fmt.Errorf("write temp file: %w", err)
	}
	if err = temp.Sync(); err != nil {
		return fmt.Errorf("fsync temp file: %w", err)
	}
	if err = temp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err = os.Chmod(tempPath, perm); err != nil {
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err = renameConfigFile(tempPath, path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	if handle, openErr := os.Open(directory); openErr == nil {
		_ = handle.Sync()
		_ = handle.Close()
	}
	return nil
}

// fillConfigData adds the redacted configuration summary.
func (app *App) fillConfigData(data *pageData) {
	data.SessionTTLHours = int(app.sessions.TTL() / time.Hour)
	if cfg := app.currentConfig(); cfg != nil {
		data.ConfigPath = cfg.SourcePath
		data.ModelCount = len(cfg.Models)
		data.SessionTTLHours = cfg.Admin.SessionTTLHours
	}
}
