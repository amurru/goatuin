# Configuration

Status: **P4 live (v1) for this page's keys.** The TOML v1 loader, strict-shape
extraction with unknown-key tolerance, inline/env/cmd secrets, per-model
overrides, web keys, validation with operator-facing boot errors, DEV-2
endpoint rejection, restart-only tagging, the atomic `Holder` snapshot, the
SQLite `db_path` wiring (P3-01/P3-02 with retention defaults), the live
`[admin]` keys (P3-03/P3-04), and the live `[inspector]` capture policy
(P3-06) are implemented in `internal/config`, `internal/store`, and
`internal/admin`. The example file is
`internal/config/example/config.example.toml`. The Elixir
`server/config.example.toml` loads unchanged. Toolchain: `go 1.26.0`
(required by `modernc.org/sqlite v1.60.1`; see `go.mod`).

`docs/SECURITY.md` owns the secret-handling rules and the execution policy
(3.14/D29). The dial-time half of the endpoint policy is ADR 0009; the
package-boundary rule that confines process execution to this package is
ADR 0010.

## Loader contract

- Format is TOML only. Unknown keys anywhere are ignored (with one exception
  below), so older binaries tolerate newer files; `schema_version` is the only
  forward-compatibility gate.
- Every validation failure is a boot failure with an operator-facing message
  (exact strings in the tables below).
- Secrets resolve eagerly at load/reload and are cached with the immutable
  snapshot; an env-var change takes effect on the next reload, not mid-run.
- The resolved config is one immutable `*Config` per generation, swapped
  atomically (`Holder.Load` -> `Validate` -> `Swap`). In-flight requests keep
  the generation they were admitted with (see `docs/PROTOCOL.md`).
- SQLite stores only UI users, sessions, request/turn logs, usage events, and
  playground conversations - never config. `db_path` names the file; there is
  no config-in-database path.

The single exception to unknown-key tolerance: `[web_tools]` with no
recognized key is an error (an empty web-tools table means "misconfigured",
not "disabled").

## Top-level keys

| Key | Type | Default | Validation / boot failure | Notes |
|---|---|---|---|---|
| `schema_version` | integer | `1` | Non-integer -> `Config schema_version must be an integer`; `> 1` -> `config schema version N is newer than this binary supports (1); upgrade goatuin`; `< 1` -> `Config schema_version must be 1` | Optional. The only forward-compatibility gate (3.8). Pinned by `config_test.go` (`TestSchemaVersion...`). |
| `endpoint` | URL string | required | Missing/empty/wrong-type -> `Config is missing required key "endpoint"` / `Config endpoint must be a string` | Global base URL; per-model `endpoint` overrides it. Pinned by `config_test.go` (`TestMissingEndpoint...`). |
| `port` | integer | `8080` | Non-integer -> `Config port must be an integer`; outside 1-65535 -> `Config port must be between 1 and 65535` | **Restart-only.** Pinned by `config_test.go`; reload behavior in Restart-only keys below. |
| `default_model` | alias string | first `[[models]]` entry | Non-string -> `Config default_model must be a string`; unmatched -> `default_model "x" does not match any [[models]] alias` | Pinned by `config_test.go` (`TestDefaultModel...`). |
| `api_key` | secret | unset | Empty inline -> `Config api_key must not be empty`; bad shape -> `Config api_key must be a non-empty string, { env = "VAR" }, or { cmd = { run = ... } }`; both env+cmd -> `Config api_key cannot set both env and cmd`; missing `run` -> `Config api_key cmd is missing required key "run"`; non-string run -> `Config api_key cmd run must be a non-empty string`; non-string args -> `Config api_key cmd args must be an array of strings`; unset env var -> `Config api_key references environment variable "VAR", which is not set`; empty env value -> `Config api_key environment variable "VAR" is empty`; failing cmd -> `Config api_key command "..." failed: ...`; empty cmd output -> `Config api_key command "..." produced empty output` | Global key; per-model `api_key` overrides it. Same union/wording for `auth_token`, `brave_api_key`, `firecrawl_api_key` with their own label. Pinned by `config_test.go` (`TestEmptyInlineAPIKey`, `TestAPIKeyEnvForm`, `TestAPIKeyEnvUnset`, `TestAPIKeyCommandForm`, `TestAPIKeyCommandFails`, `TestAPIKeyCommandEmptyOutput`, `TestSecretErrors`, `TestAuthTokenSecret`). |
| `[request.headers]` | table string->string | absent (nil = adapter default) | Non-table -> `Config [request] must be a table`; non-string value -> `Config [request.headers] value "name" must be a string` | Replaces the default entirely; an explicitly empty table means "no default headers". Sorted by name; `{{api_key}}` template expansion. Pinned by `config_test.go` (`TestRequestHeadersSortedAndExpanded`). |
| `[request.body]` | table | absent | Non-table -> `Config [request.body] must be a table` | Extra chat-completions body fields; arbitrary TOML values mapped to JSON, sorted key order. Per-model `body` merges over it (model wins). Reserved extra-body keys are rejected by the endpoint options (P0-18). |
| `[web_tools]` | table | absent | Non-table -> `Config [web_tools] must be a table`; no recognized key -> `Config [web_tools] must include brave_api_key, firecrawl_api_key, exa_api_key, tavily_api_key, or searxng_url`; bad provider -> `Config web_search_provider must be one of "brave", "firecrawl", "searxng", "exa", "tavily", or "duckduckgo", got "..."`; provider without its credential -> `Config web_search_provider "<name>" requires <key>`; bad SearXNG URL -> `Config searxng_url: <endpoint validation error>` | `brave_api_key`, `firecrawl_api_key`, `exa_api_key`, `tavily_api_key` (secrets, same union as `api_key`), `searxng_url` (plain http(s) URL, DEV-2 validated), and `web_search_provider` (`brave`, `firecrawl`, `searxng`, `exa`, `tavily`, or `duckduckgo`). At least one credential or URL is required when the table is present, unless the provider is the credential-free `duckduckgo`. `web_scrape` registers per `firecrawl_api_key` in the fixed `web_search` then `web_scrape` order (prompt-cache contract). `web_search` uses the explicit provider, or auto-discovers brave > exa > tavily > searxng from configured credentials; Firecrawl is never auto-selected for search (its key alone stays scrape-only), so `web_search_provider = "firecrawl"` is explicit, and DuckDuckGo (no credential) is never auto-selected either. DuckDuckGo is best-effort HTML scraping of the lite page: its anomaly challenge surfaces as `Search failed: DuckDuckGo returned a bot challenge`. Pinned by `internal/webtools/web_tools_test.go`, `internal/instance/webtools_test.go`, and `config_test.go` (`TestWebToolsSearchProviderSelection`, `TestWebToolsSearchProviderValidation`). |
| `prompt_fn` | `"default"` or `"concise"` | `"default"` (off) | Anything else -> `Config prompt_fn must be "default" or "concise", got "banana"` | The concise-flag divergence (D18). When `"concise"`, the controller restores a request-decoded `"concise"` after the reference feature gate (P1-05 step 4b); it never flips `llm_selection_enabled`. Pinned by `config_test.go` (`TestPromptFnValidation`, `TestPromptFnDefaultOff`, `TestPromptFnConcise`). |
| `dev_mode` | boolean | `false` | Non-boolean -> `Config dev_mode must be a boolean` | Host prompt input (P1-02): threads into the system-prompt settings. Pinned by `config_test.go` (`TestPromptSettingsDefaults`, `TestPromptSettingsParsed`, `TestPromptSettingsValidation`). |
| `safety_prompt` | string | `""` | Non-string -> `Config safety_prompt must be a string` | Host prompt input (P1-02). Pinned by `config_test.go` (`TestPromptSettingsDefaults`, `TestPromptSettingsParsed`). |
| `extra_guidance` | string | absent (nil) | Non-string -> `Config extra_guidance must be a string` | Host prompt input (P1-02). An explicitly empty value means absent; a non-empty value becomes set. Pinned by `config_test.go` (`TestExtraGuidanceEmptyIsNil`). |
| `keepalive_seconds` | integer | `15` | Non-integer -> `Config keepalive_seconds must be an integer`; `<= 0` -> `Config keepalive_seconds must be greater than 0` | SSE keepalive cadence (P1-07). Pinned by `config_test.go` (`TestKeepaliveAndBodyLimit`). See `docs/PROTOCOL.md`. |
| `auth_token` | secret | unset (open) | Same union/wording as `api_key` with the `auth_token` label | CLI bearer token. Empty = open surface; set = exact `Bearer <token>` gate on `/api/cli/*` (see `docs/PROTOCOL.md`). Never unlocks admin or `/metrics`. |
| `db_path` | path string | `""` (no store) | Non-string -> `Config db_path must be a string` | **Live (P3-01/P3-02):** names the SQLite file. Empty means NoopStore mode (CLI works, `/readyz` ignores the DB, admin renders the `Store not configured` 503). When set, boot opens, migrates (`schema_migrations`, forward-only, idempotent), and applies `PRAGMA journal_mode=WAL` plus `busy_timeout=5000` (pinned by `internal/store/sqlite/store_test.go` `TestOpenConfiguresWALAndBusyTimeout`); retention prunes `request_log` to 10,000 rows / 30 days and raw `usage_events` to 90 days with daily aggregates kept (pinned by `internal/store/retention_test.go`, `internal/store/aggregate_test.go`). **Restart-only.** Pinned by `config_test.go`; reload behavior in Restart-only keys below. |
| `request_body_limit_mb` | integer | `16` | Non-integer -> `Config request_body_limit_mb must be an integer`; `<= 0` -> `Config request_body_limit_mb must be greater than 0` | CLI body cap in MiB (D6). Pinned by `config_test.go` (`TestKeepaliveAndBodyLimit`). 16 MiB / 400 `invalid_request` is the documented divergence from the reference's 8 MiB / 413. See `docs/PROTOCOL.md` for the exact bodies. |
| `[log]` | table | `level = "info"`, `format = "json"` | Non-table -> `Config [log] must be a table`; bad level -> `Config log.level must be one of "debug", "info", "warn", or "error", got "..."`; bad format -> `Config log.format must be "json" or "text", got "..."` | Live in P1-09 (slog setup, request-scoped fields, shared scrubber). Pinned by `config_test.go` (`TestInspectorAndLogValidation`). |
| `[inspector]` | table | `content = "full"`, `max_payload_bytes = 4096` | Non-table -> `Config [inspector] must be a table`; bad content -> `Config inspector.content must be "full" or "off", got "..."`; non-positive max -> `Config inspector.max_payload_bytes must be an integer` / `Config inspector.max_payload_bytes must be greater than 0` | **Live (P3-06):** `content = "full"` stores DEV-4-redacted payloads truncated to `max_payload_bytes` per payload; `"off"` stores metadata only (zero payload bytes). The per-frame recorder cap honors the value live (default 4096). Persistence runs through the bounded 1024-slot drop-oldest queue (`goatuin_inspector_dropped_total` / `goatuin_inspector_queue_depth`). Pinned by `config_test.go` (`TestInspectorAndLogValidation`), `controller_test.go` (`TestServeChatInspectorPayloadLimit`), `internal/store/recorder_test.go`, and `internal/admin/requests_test.go`. |
| `[admin]` | table | `enabled = true`, `prefix = "/admin"`, `session_ttl_hours = 168` | Non-table -> `Config [admin] must be a table`; bad enabled -> `Config admin.enabled must be a boolean`; bad prefix -> `Config admin.prefix must be a string` / `Config admin.prefix must start with "/"`; bad TTL -> `Config admin.session_ttl_hours must be an integer` / `Config admin.session_ttl_hours must be greater than 0` | **Live (P3-03/P3-04):** `enabled` and `prefix` are **restart-only**; the UI (auth, CSRF, dashboard, editor, playground), the 2 MiB admin body cap, and the 4 KiB login cap are live. Pinned by `config_test.go` (`TestAdminDefaultsAndValidation`, `TestRestartOnlyClassification`). |

## `[[models]]` entries

At least one entry is required, else `Config needs at least one [[models]]
entry`. A non-table entry gives `Config [[models]] entry must be a table`.
Duplicate aliases give `Config [[models]] alias "x" is duplicated`.
Errors inside an entry carry the operator prefix
`Invalid config for model "alias": <detail>`.

| Key | Type | Default | Validation / boot failure | Notes |
|---|---|---|---|---|
| `alias` | string | required | Missing/empty -> `Config [[models]] entry is missing required key "alias"` (for the entry) | Catalog key; what clients send as `config.model`. |
| `model` | string (provider ID) | required | Missing/empty -> `Config [[models]] entry "alias" is missing required key "model"` | Sent on the upstream wire (`model: ...`). |
| `name` | string | `alias` | Non-string -> `Invalid config for model "alias": name must be a string` | `DisplayName`; served as `name` in `/api/cli/models`. |
| `description` | string | `""` | Non-string -> `...: description must be a string` | Served as `description` in `/api/cli/models`. |
| `endpoint` | URL string | inherits global | Empty/wrong-type -> `...: endpoint must be a non-empty string`; link-local/metadata -> `Invalid config for model "alias": endpoint URL "..." resolves to a link-local or metadata address, which is not allowed` (DEV-2) | Per-model override. Loopback and RFC1918 validate; link-local and metadata fail at boot. The dial-time half of the policy (ADR 0009) re-checks every connection. Pinned by `config_test.go` (`TestDEV2MetadataRejected`, `TestDEV2LoopbackAccepted`, `TestDEV2RFC1918Accepted`). |
| `api_key` | secret | inherits global | Same union/wording as the global key, under the per-model prefix | Per-model override. |
| `headers` | table string->string | inherits global | Non-string value -> per-model header error | Replaces the global table when present; an explicitly empty table means "no default headers". Sorted by name. |
| `extra_headers` | table string->string | none | Same shape as `headers` | Merged over the effective table (sorted); never suppresses the default on its own. An empty `extra_headers` table preserves the default auth header. Pinned by `config_test.go`. |
| `body` | table | merged over global | Non-table -> per-model body error | Extra chat-completions body fields; the model wins on duplicate names. For `protocol = "responses"` the body is carried but the chat-completions-shaped `Options.Path` is not the responses wire shape (P2-01 builds its own request). |
| `protocol` | `"chat_completions"` or `"responses"` | `"chat_completions"` | Anything else -> `...: protocol must be "chat_completions" or "responses", got "..."` | Selects the upstream adapter: the chat-completions endpoint or the Responses API (`internal/provider/responses`, live since P2-01). Pinned by `config_test.go` (`TestProtocolValidation`). |
| `temperature` | number | unset | Non-number -> `...: temperature must be a number` | Passed to the upstream request when set. |
| `max_tokens` | integer | unset | Non-integer -> `...: max_tokens must be an integer`; `<= 0` -> `...: max_tokens must be greater than 0` | Maps to `max_completion_tokens` on chat-completions and `max_output_tokens` on responses (P2-01). |
| `reasoning` | table `{effort, summary}` | unset | Non-table -> `...: reasoning must be a table`; non-string fields -> `...: reasoning effort/summary must be a string` | Only the keys the Responses API understands; carried for P2-01. |
| `timeout_seconds` | integer | `300` | Non-integer -> `...: timeout_seconds must be an integer`; `<= 0` -> `...: timeout_seconds must be greater than 0` | Per-attempt upstream deadline (P1-08). Per attempt, not per turn: the default budget's worst case is ~900s plus backoff (see Timeout budget below). Pinned by `internal/httpapi/controller_test.go` (`timedModelConfig`: 45s/3 propagates via `modelTiming`). |
| `retries` | integer | `2` | Non-integer -> `...: retries must be an integer`; `< 0` -> `...: retries must be greater than or equal to 0` | Pre-stream 429/5xx retry budget (P1-08). `0` disables retries. |

## Secret forms

`api_key`, per-model `api_key`, `brave_api_key`, `firecrawl_api_key`,
`exa_api_key`, `tavily_api_key`, and `auth_token` accept:

- An inline non-empty string.
- `{env = "VAR"}`: read at boot or reload. Unset -> `... references
  environment variable "VAR", which is not set`; empty -> `...
  environment variable "VAR" is empty`.
- `{cmd = {run = "...", args = [...]}}`: run at boot or reload, trim stdout;
  empty output or non-zero exit fails naming the label (`... command "..."
  produced empty output` / `... command "..." failed: ...`).

Both `env` and `cmd` together is `... cannot set both env and cmd`. A table
with neither is the same "must be a non-empty string ..." shape error as a
wrong-typed value. Display forms never reveal values: `set (inline)`,
`set (env:VAR)`, `set (cmd)`, `unset` (`Secret.String`); `%v`/`%#v` route
through the redacted form (`Format`/`GoString`).

The `cmd` form is the only process execution in the server and lives only in
`internal/config/secrets.go`. `make check-exec` and `internal/buildtest`
enforce that no other package imports `os/exec` (3.14/D29, ADR 0010, P1-14).

## Restart-only keys

`port`, `db_path`, `admin.enabled`, `admin.prefix` cannot take effect in a
running process (re-listening, reopening SQLite, re-mounting the mux). A
reload (SIGHUP or the P3 config editor) that changes one of them applies all
live keys but **refuses the changed restart-only value**, keeping the old one,
and logs one warning per refused key (`restart-only key "port" changed but
was not applied; restart required`); the dashboard shows a "restart required"
indicator while a refused change is pending (P3-08 surfaces this; the tagging
is live now via `RestartOnlyChanged`/`RestartOnlyChanges`).

## Timeout budget (P1-08)

`timeout_seconds` is per attempt. With the default retry budget (2 retries,
3 attempts at 300s each), the worst case before the client sees an error is
roughly 900s plus backoff, during which keepalives hold the stream open.
This is accepted and documented because capping the aggregate would change
the retry semantics operators expect from per-model knobs. See
`docs/PROTOCOL.md` (Retry policy) and `internal/engine/driver/retry.go`.

## Keepalive and body-limit knobs

- `keepalive_seconds` (default 15): the SSE comment cadence. Must be `> 0`.
  See `docs/PROTOCOL.md`.
- `request_body_limit_mb` (default 16): the CLI body cap. Must be `> 0`.
  See `docs/PROTOCOL.md` (D6 divergence).

## Implemented divergences to know while configuring

- **Concise flag (D18)**: `prompt_fn = "concise"` lets a client that asks for
  the concise variant receive it. Default off is byte-identical parity.
- **Safety hardening (DEV-1)**: the scanner is hardened regardless of config;
  there is no opt-out key, ever (OQ-1).
- **Endpoint rejection (DEV-2 + ADR 0009)**: a `[[models]]` entry whose
  endpoint resolves to a link-local or cloud-metadata address fails
  validation. Loopback and RFC1918 endpoints validate. Every upstream dial
  re-validates at dial time (fail closed on resolution failure), never follows
  redirects, and ignores environment proxies - so an upstream that only works
  through a proxy, or that redirects, behaves differently here (ordinary
  non-2xx failure, detail in logs/inspector only).
- **Body limit (D6)**: 16 MiB with a 400 `invalid_request` response, versus
  the reference's framework default of 8 MiB with 413.
- **Timeout budget (P1-08)**: `timeout_seconds` is per attempt; the default
  worst case is ~900s plus backoff, covered by keepalives.

## Non-goals

- TOML is the only source of truth for server, model, and auth config.
- The database will store UI users, sessions, request/turn logs, usage events,
  and playground conversations, never config.
- Unknown keys are ignored so older binaries tolerate newer files;
  `schema_version` is the only forward-compatibility gate.
