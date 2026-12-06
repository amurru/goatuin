// Package instance composes a validated configuration, model catalog, and
// provider backends into one immutable serving instance.
//
// It ports the standalone composition from atuin-ai-core's instance.gleam:
// the model catalog and per-model backend lookup, the host-specific prompt
// settings, the server-side tool registrations, the client capability
// bindings, and the ports through which a turn touches the outside world
// (limits, recording, tool-result persistence, observability). The engine sees
// these through interfaces only.
package instance
