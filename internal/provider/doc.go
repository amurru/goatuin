// Package provider adapts goatuin's internal chat requests to upstream LLM
// APIs and decodes their streaming responses into engine adapter events.
//
// It owns the Provider/StreamDecoder seam the driver consumes. Concrete
// adapters live in subpackages: openaiendpoint assembles OpenAI-compatible
// /chat/completions requests and openaicompat decodes their streams. This
// package stays net/http-free (blueprint 3.2); the HTTP request type is named
// through an alias whose definition lives in openaiendpoint.
package provider
