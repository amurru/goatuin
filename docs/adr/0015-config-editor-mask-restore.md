# ADR 0015: Config editor mask and restore

- **Status:** Accepted
- **Date:** 2026-12-09
- **Deciders:** project maintainers
- **Related:** blueprint specs P3-07/P3-08, section 3.8, decisions D15/D22

## Context

The admin config editor must let operators edit TOML in a browser without
ever writing a plaintext secret to disk or leaking one to the page. Inline
secrets already in the file must survive untouched saves byte-for-byte
(comments, unknown keys, ordering preserved), while any new or edited
secret must become an env/cmd reference. Header values are the hole: a
non-template `[request.headers]` value can carry a literal credential the
secret masker (which keys on known secret names) cannot see.

## Decision

Masked-span text editing with restore-on-save:

- Load the raw TOML text and mask every inline secret value as
  `«secret:N»` spans (`PlaceholderOpen` `«secret:`, `PlaceholderClose`
  `»`); untouched spans restore byte-exactly, so a no-touch save is
  byte-identical.
- An edited placeholder must become an `{ env = ... }` or `{ cmd = ... }`
  reference; any literal replacement or new inline secret is rejected with
  `secrets must be configured as env or cmd references`.
- Validation is the full P1-01 `Load` plus `Validate` on the restored
  text; errors render line-referenced and nothing touches disk on failure.
- A non-template header value that looks like a literal credential draws a
  warning naming `request.headers.<name>`, never an error; heuristic hits
  join the shared DEV-4 scrub set at load/reload.
- Saves write a same-directory temp file, `fsync`, `rename` atomically,
  then run the SIGHUP reload path; editor text is bounded to
  `The configuration text is limited to 1 MiB.` within the 2 MiB admin cap.

## Consequences

Comments and unknown keys survive round-trips; secrets can only move
toward references, never toward literals. The dashboard redacts all
header values wholesale (D15 hole closure), so a warned-about literal is
scrubbed from logs and inspector payloads too. Tests pin the round-trip
identity, the exact rejection string, the warning naming, the disk-untouched
failure, crash-safety, and the 1 MiB bound.

## Alternatives considered

- **Structured form fields per key** - rejected: drops comments, unknown
  keys, and ordering; loses the byte-for-byte guarantee.
- **Reject literal header values as errors** - rejected: such headers are
  legal config and often harmless; warn, redact, and scrub instead.
- **Allow new inline secrets from the editor** - rejected: the browser is
  the wrong place to mint long-lived plaintext secrets.

## References

- `docs/BLUEPRINT.md` specs P3-07/P3-08, D15/D22
- `internal/config/mask.go`, `internal/admin/configeditor.go`
- `internal/config/mask_test.go`, `internal/admin/configeditor_test.go`
- `docs/ADMIN.md` (config editor), `docs/SECURITY.md` (config editor
  secret handling)

CHANGELOG records the what (P3-07 entry); this ADR records the why and
the rejected alternatives, per the 3.12 one-way-door rule. Editor
presentation tweaks stay CHANGELOG-only.
