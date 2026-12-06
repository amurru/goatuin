package webtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const firecrawlScrapeEndpoint = "https://api.firecrawl.dev/v1/scrape"

// maxURLBytes is the DEV-6 cap on a model-supplied scrape URL. It is counted
// in bytes, not runes.
const maxURLBytes = 8192

// Scrape executes the web_scrape tool against the Firecrawl API and shapes the
// markdown result. An error return becomes an error tool result.
func Scrape(ctx context.Context, env Env, input any) (string, error) {
	target, ok := requiredStringParam(input, "url")
	if !ok {
		return "", errors.New("web_scrape requires 'url' parameter")
	}
	if len([]byte(target)) > maxURLBytes {
		return "", errors.New("web_scrape url exceeds 8192-byte limit")
	}
	if env.FirecrawlAPIKey == "" {
		return "", errors.New("Firecrawl API key not configured")
	}
	transport, err := transportFor(env)
	if err != nil {
		return "", err
	}

	request := HTTPRequest{
		Method: Post,
		URL:    firecrawlScrapeEndpoint,
		Headers: []Header{
			{Name: "Authorization", Value: "Bearer " + env.FirecrawlAPIKey},
			{Name: "Content-Type", Value: "application/json"},
		},
		Body: `{"url":` + jsonString(target) +
			`,"formats":["markdown"],"onlyMainContent":true,"timeout":30000}`,
		Timeout: 35 * time.Second,
	}

	response, err := transport(ctx, request)
	if err != nil {
		return "", errors.New("Scrape failed: " + err.Error())
	}

	switch response.Status {
	case 200:
		var decoded any
		if err := json.Unmarshal([]byte(response.Body), &decoded); err != nil {
			return "", errors.New("Scrape failed: invalid JSON response")
		}
		shaped, err := FirecrawlResult(decoded)
		switch {
		case err == nil:
			return shaped, nil
		case errors.Is(err, ErrMissingMarkdown):
			return "", errors.New("Scrape failed: no markdown content returned")
		default:
			return "", errors.New("Scrape failed: unexpected response format")
		}
	case 402:
		return "", errors.New("Payment required for scraping service")
	case 429:
		return "", errors.New("Rate limit exceeded")
	default:
		return "", fmt.Errorf("Scrape failed: HTTP %d", response.Status)
	}
}

// jsonString encodes a string as compact JSON without HTML escaping, matching
// the Gleam json.string encoder used by the request body.
func jsonString(value string) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return `""`
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}
