package instance

import (
	"context"

	"github.com/amurru/goatuin/internal/config"
	guarded "github.com/amurru/goatuin/internal/provider/transport"
	"github.com/amurru/goatuin/internal/tools"
	"github.com/amurru/goatuin/internal/webtools"
)

// registerWebTools registers the server-side web tools enabled by the
// configured keys, in the fixed order web_search then web_scrape.
// Registration order is the wire order and the prompt-cache contract.
//
// web_search uses the effective search provider (see
// config.WebToolsConfig.EffectiveSearchProvider); web_scrape is registered
// whenever a Firecrawl key is set.
//
// The executors are the P0-20 webtools implementations. The transport is the
// one injected through WithWebTransport (tests, or the HTTP composition root);
// when none was injected the production guarded transport is the default. An
// explicit nil injection keeps the loud ErrNoTransport behaviour.
func (i *Instance) registerWebTools(cfg config.WebToolsConfig) *Instance {
	if !cfg.Enabled() {
		return i
	}

	provider := cfg.EffectiveSearchProvider()
	env := webtools.Env{
		SearchProvider:  string(provider),
		BraveAPIKey:     cfg.BraveAPIKey.Value(),
		FirecrawlAPIKey: cfg.FirecrawlAPIKey.Value(),
		ExaAPIKey:       cfg.ExaAPIKey.Value(),
		TavilyAPIKey:    cfg.TavilyAPIKey.Value(),
		SearxngURL:      cfg.SearxngURL,
		Transport:       i.webToolTransport(),
	}

	next := i
	if provider != "" {
		next = next.WithServerTool(tools.WebSearch(), func(ctx context.Context, input any) (string, error) {
			return webtools.Search(ctx, env, input)
		})
	}
	if cfg.FirecrawlAPIKey.IsSet() {
		next = next.WithServerTool(tools.WebScrape(), func(ctx context.Context, input any) (string, error) {
			return webtools.Scrape(ctx, env, input)
		})
	}
	return next
}

// webToolTransport resolves the transport the registered executors use: the
// injected one when WithWebTransport ran (including an explicit nil), the
// production guarded default otherwise.
func (i *Instance) webToolTransport() webtools.Transport {
	if i.webTransportSet {
		return i.webTransport
	}
	return guarded.NewWebToolsTransport(nil)
}
