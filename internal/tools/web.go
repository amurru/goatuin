package tools

import "github.com/amurru/goatuin/internal/tools/jsonschema"

const (
	webSearchDescription = "Searches the web for information to help answer the user's question.\nUse this when you need current information, documentation, or examples\nthat you don't have in your training data.\nLimited to 5 searches per conversation turn.\n"

	webScrapeDescription = "Fetches and extracts text content from a specific URL.\nUse this when web_search returns a relevant URL and you need\nthe full content (documentation, examples, etc.).\nLimited to 3 scrapes per conversation turn.\n"
)

// WebSearch returns the server-side web_search tool definition. The executor
// lives in internal/webtools; this package only owns the wire definition.
func WebSearch() ToolDefinition {
	return ToolDefinition{
		Name:        "web_search",
		Description: webSearchDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"query",
				jsonschema.String().Description("The search query to execute"),
			),
		),
	}
}

// WebScrape returns the server-side web_scrape tool definition. The executor
// lives in internal/webtools; this package only owns the wire definition.
func WebScrape() ToolDefinition {
	return ToolDefinition{
		Name:        "web_scrape",
		Description: webScrapeDescription,
		Parameters: jsonschema.Object(
			jsonschema.Prop(
				"url",
				jsonschema.String().Description("The URL to fetch and scrape"),
			),
		),
	}
}
