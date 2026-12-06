// Package httpapi serves the /api/cli/* routes and health endpoints.
//
// The metrics endpoint is a reserved route constant (P2-05); it is not mounted
// until the metrics registry lands, so the package does not yet serve metrics.
package httpapi
