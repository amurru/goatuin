package instance

import (
	"context"

	"github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/tools"
	"github.com/amurru/goatuin/internal/webtools"
)

// registerWebTools registers the server-side web tools enabled by the
// configured keys, in the fixed order web_search then web_scrape.
// Registration order is the wire order and the prompt-cache contract.
//
// The executors are the P0-20 webtools implementations; the transport was
// injected through WithWebTransport (the HTTP surface owns the net/http
// implementation, per blueprint 3.2).
func (i *Instance) registerWebTools(cfg config.WebToolsConfig) *Instance {
	if !cfg.Enabled() {
		return i
	}

	env := webtools.Env{
		BraveAPIKey:     cfg.BraveAPIKey.Value(),
		FirecrawlAPIKey: cfg.FirecrawlAPIKey.Value(),
		Transport:       i.webTransport,
	}

	next := i
	if cfg.BraveAPIKey.IsSet() {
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
