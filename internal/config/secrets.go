package config

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// SecretKind discriminates the three supported secret forms. This file is the
// only place in the tree that executes a process: the operator-configured
// `{ cmd = ... }` fetch. `make check-exec` and internal/buildtest enforce that
// confinement (blueprint 3.14/D29).
type SecretKind uint8

const (
	// SecretUnset is the zero value: no secret configured.
	SecretUnset SecretKind = iota
	// SecretInline is a literal value from the TOML file.
	SecretInline
	// SecretEnv reads an environment variable at boot/reload.
	SecretEnv
	// SecretCommand runs a fixed operator command at boot/reload and trims
	// stdout.
	SecretCommand
)

// Secret is a resolved configuration secret. The resolved value is cached with
// the immutable snapshot, so a reload is what picks up an env-var change. The
// formatting methods redact the value; use Value for the one call site that
// needs it (header assembly).
type Secret struct {
	kind    SecretKind
	value   string
	envVar  string
	command string
	args    []string
}

// IsSet reports whether a secret was configured.
func (secret Secret) IsSet() bool {
	return secret.kind != SecretUnset
}

// Kind reports the configured secret form.
func (secret Secret) Kind() SecretKind {
	return secret.kind
}

// Value returns the resolved secret value. It is empty when unset.
func (secret Secret) Value() string {
	return secret.value
}

// Source describes where the secret came from without revealing it:
// "inline", "env:VAR", "cmd:run", or "" when unset. The dashboard and the
// config editor display this form.
func (secret Secret) Source() string {
	switch secret.kind {
	case SecretInline:
		return "inline"
	case SecretEnv:
		return "env:" + secret.envVar
	case SecretCommand:
		return "cmd:" + secret.command
	default:
		return ""
	}
}

// String renders a redacted display form, for example `set (env:VAR)`.
func (secret Secret) String() string {
	switch secret.kind {
	case SecretInline:
		return "set (inline)"
	case SecretEnv:
		return "set (env:" + secret.envVar + ")"
	case SecretCommand:
		return "set (cmd)"
	default:
		return "unset"
	}
}

// GoString keeps %#v from printing the value.
func (secret Secret) GoString() string {
	return secret.String()
}

// parseSecret decodes the string | {env = "VAR"} | {cmd = {run = ..., args = [...]}}
// union. Returned errors are bare details such as `api_key must not be empty`;
// callers add either the global `Config ` prefix or the per-model prefix.
func parseSecret(raw any, label string) (Secret, error) {
	switch value := raw.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return Secret{}, fmt.Errorf("%s must not be empty", label)
		}
		return Secret{kind: SecretInline, value: value}, nil
	case map[string]any:
		return parseSecretTable(value, label)
	default:
		return Secret{}, fmt.Errorf(
			"%s must be a non-empty string, { env = \"VAR\" }, or { cmd = { run = ... } }",
			label,
		)
	}
}

func parseSecretTable(table map[string]any, label string) (Secret, error) {
	envRaw, hasEnv := table["env"]
	cmdRaw, hasCmd := table["cmd"]
	switch {
	case hasEnv && hasCmd:
		return Secret{}, fmt.Errorf("%s cannot set both env and cmd", label)
	case hasEnv:
		envVar, ok := envRaw.(string)
		if !ok || strings.TrimSpace(envVar) == "" {
			return Secret{}, fmt.Errorf("%s env must be a non-empty environment variable name", label)
		}
		return Secret{kind: SecretEnv, envVar: envVar}, nil
	case hasCmd:
		return parseCommandSecret(cmdRaw, label)
	default:
		return Secret{}, fmt.Errorf(
			"%s must be a non-empty string, { env = \"VAR\" }, or { cmd = { run = ... } }",
			label,
		)
	}
}

func parseCommandSecret(raw any, label string) (Secret, error) {
	table, ok := raw.(map[string]any)
	if !ok {
		return Secret{}, fmt.Errorf("%s cmd must be a table with a run key", label)
	}
	runRaw, ok := table["run"]
	if !ok {
		return Secret{}, fmt.Errorf("%s cmd is missing required key \"run\"", label)
	}
	run, ok := runRaw.(string)
	if !ok || strings.TrimSpace(run) == "" {
		return Secret{}, fmt.Errorf("%s cmd run must be a non-empty string", label)
	}

	var args []string
	if argsRaw, ok := table["args"]; ok {
		switch values := argsRaw.(type) {
		case []any:
			args = make([]string, len(values))
			for index, value := range values {
				arg, ok := value.(string)
				if !ok {
					return Secret{}, fmt.Errorf("%s cmd args must be an array of strings", label)
				}
				args[index] = arg
			}
		case []string:
			args = append([]string(nil), values...)
		default:
			return Secret{}, fmt.Errorf("%s cmd args must be an array of strings", label)
		}
	}
	return Secret{kind: SecretCommand, command: run, args: args}, nil
}

// resolveSecret reads the environment variable or runs the command. Inline
// secrets are already resolved. Errors are bare details; callers add the
// global or per-model prefix.
//
// Boot-error wording divergences from the Elixir reference (config.ex:70-131).
// P1-01 says "exact for the inherited subset", but docs/CONFIG.md pins the Go
// sentences below, so they are recorded rather than silently aligned. Each pair
// is Go / Elixir:
//
//	Config api_key references environment variable "VAR", which is not set
//	  / Config names api_key env var VAR, but it is not set
//	Config api_key cmd is missing required key "run"
//	  / Config api_key specified `cmd` with no `run` option
//	Config api_key command "true" produced empty output
//	  / Config api_key cmd produced an empty value
//	Config api_key command "false" failed: exit status 1
//	  / Config api_key cmd failed with exit N
//	Config [web_tools] must include brave_api_key, firecrawl_api_key, exa_api_key, tavily_api_key, or searxng_url
//	  / Config [web_tools] needs brave_api_key and/or firecrawl_api_key
//	Config api_key must be a non-empty string, { env = "VAR" }, or { cmd = { run = ... } }
//	  / Config api_key must have an `env` or `cmd` key or be a string, got: ...
//
// The empty-env error (environment variable "VAR" is empty) has no Elixir
// counterpart: System.get_env returns "" and the reference accepts it, so
// goatuin rejects it as a hardening. The four blueprint-pinned strings are
// unchanged: missing endpoint, no models, bad default_model, empty inline
// api_key. TestBootErrorWordingPinned pins this table.
func resolveSecret(secret Secret, label string) (Secret, error) {
	switch secret.kind {
	case SecretEnv:
		value, ok := os.LookupEnv(secret.envVar)
		if !ok {
			return Secret{}, fmt.Errorf(
				"%s references environment variable %q, which is not set",
				label,
				secret.envVar,
			)
		}
		if value == "" {
			return Secret{}, fmt.Errorf(
				"%s environment variable %q is empty",
				label,
				secret.envVar,
			)
		}
		secret.value = value
		return secret, nil
	case SecretCommand:
		output, err := exec.Command(secret.command, secret.args...).Output()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				detail := strings.TrimSpace(string(exitErr.Stderr))
				if detail != "" {
					return Secret{}, fmt.Errorf(
						"%s command %q failed: %v: %s",
						label, secret.command, err, detail,
					)
				}
			}
			return Secret{}, fmt.Errorf("%s command %q failed: %v", label, secret.command, err)
		}
		value := strings.TrimSpace(string(output))
		if value == "" {
			return Secret{}, fmt.Errorf("%s command %q produced empty output", label, secret.command)
		}
		secret.value = value
		return secret, nil
	default:
		return secret, nil
	}
}
