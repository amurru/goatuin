package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
	"github.com/amurru/goatuin/internal/provider/responses"
)

// Load reads, parses, resolves secrets, and validates a TOML configuration.
// A successful return is an immutable snapshot; failures are operator-facing
// boot errors.
func Load(path string) (*Config, error) {
	return LoadWithBase(path, nil)
}

// LoadWithBase is Load with a running snapshot to compare restart-only keys
// against. The returned config carries RestartOnlyChanged; the caller decides
// whether to apply it or keep the old value (P3-08).
func LoadWithBase(path string, base *Config) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file %q: %w", path, err)
	}
	return loadBytes(data, path, base)
}

// LoadBytes validates TOML already in memory. It is the seam the config editor
// (P3-07) and tests use; SourcePath is empty and there is no restart-only base.
func LoadBytes(data []byte) (*Config, error) {
	return loadBytes(data, "", nil)
}

// LoadBytesWithBase is LoadBytes with a running snapshot to compare
// restart-only keys against.
func LoadBytesWithBase(data []byte, base *Config) (*Config, error) {
	return loadBytes(data, "", base)
}

func loadBytes(data []byte, source string, base *Config) (*Config, error) {
	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if document == nil {
		document = map[string]any{}
	}

	config, err := build(document)
	if err != nil {
		return nil, err
	}
	config.SourcePath = source
	config.LoadedAt = time.Now().UTC()
	config.RestartOnlyChanged = config.RestartOnlyChanges(base)
	return config, nil
}

func build(document map[string]any) (*Config, error) {
	config := &Config{
		SchemaVersion:      SupportedSchemaVersion,
		Port:               8080,
		PromptFn:           PromptFnDefault,
		KeepaliveSeconds:   15,
		RequestBodyLimitMB: 16,
		Admin: AdminConfig{
			Enabled:         true,
			Prefix:          "/admin",
			SessionTTLHours: 168,
		},
		Inspector: InspectorConfig{Content: "full", MaxPayloadBytes: 4096},
		Log:       LogConfig{Level: "info", Format: "json"},
	}

	if err := readSchemaVersion(document, config); err != nil {
		return nil, err
	}

	if value, ok := document["port"]; ok {
		port, ok := intValue(value)
		if !ok {
			return nil, fmt.Errorf("Config port must be an integer")
		}
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("Config port must be between 1 and 65535")
		}
		config.Port = port
	}

	endpoint, err := requiredEndpoint(document)
	if err != nil {
		return nil, err
	}
	config.Endpoint = endpoint

	apiKey, err := readOptionalSecret(document, "api_key")
	if err != nil {
		return nil, err
	}
	config.APIKey = apiKey

	request, err := parseRequest(document["request"])
	if err != nil {
		return nil, err
	}
	config.Request = request

	webTools, err := parseWebTools(document["web_tools"])
	if err != nil {
		return nil, err
	}
	config.WebTools = webTools

	authToken, err := readOptionalSecret(document, "auth_token")
	if err != nil {
		return nil, err
	}
	config.AuthToken = authToken

	if value, ok := document["prompt_fn"]; ok {
		promptFn, err := readPromptFn(value)
		if err != nil {
			return nil, err
		}
		config.PromptFn = promptFn
	}

	if value, ok := document["dev_mode"]; ok {
		enabled, ok := boolValue(value)
		if !ok {
			return nil, fmt.Errorf("Config dev_mode must be a boolean")
		}
		config.DevMode = enabled
	}

	if value, ok := document["safety_prompt"]; ok {
		text, ok := stringValue(value)
		if !ok {
			return nil, fmt.Errorf("Config safety_prompt must be a string")
		}
		config.SafetyPrompt = text
	}

	if value, ok := document["extra_guidance"]; ok {
		text, ok := stringValue(value)
		if !ok {
			return nil, fmt.Errorf("Config extra_guidance must be a string")
		}
		// An explicitly empty value means "no extra guidance", the same
		// state as an absent key; a non-empty value becomes One(Some(...)).
		if text != "" {
			config.ExtraGuidance = &text
		}
	}

	if value, ok := document["keepalive_seconds"]; ok {
		seconds, ok := intValue(value)
		if !ok {
			return nil, fmt.Errorf("Config keepalive_seconds must be an integer")
		}
		if seconds <= 0 {
			return nil, fmt.Errorf("Config keepalive_seconds must be greater than 0")
		}
		config.KeepaliveSeconds = seconds
	}

	if value, ok := document["request_body_limit_mb"]; ok {
		limit, ok := intValue(value)
		if !ok {
			return nil, fmt.Errorf("Config request_body_limit_mb must be an integer")
		}
		if limit <= 0 {
			return nil, fmt.Errorf("Config request_body_limit_mb must be greater than 0")
		}
		config.RequestBodyLimitMB = limit
	}

	if value, ok := document["db_path"]; ok {
		path, ok := stringValue(value)
		if !ok {
			return nil, fmt.Errorf("Config db_path must be a string")
		}
		config.DBPath = path
	}

	admin, err := validateAdmin(document["admin"], config.Admin)
	if err != nil {
		return nil, err
	}
	config.Admin = admin

	inspector, err := validateInspector(document["inspector"], config.Inspector)
	if err != nil {
		return nil, err
	}
	config.Inspector = inspector

	logConfig, err := validateLog(document["log"], config.Log)
	if err != nil {
		return nil, err
	}
	config.Log = logConfig

	models, err := buildModels(document["models"], endpoint, apiKey, request)
	if err != nil {
		return nil, err
	}
	config.Models = models

	defaultModel, err := resolveDefaultModel(document["default_model"], models)
	if err != nil {
		return nil, err
	}
	config.DefaultModel = defaultModel

	return config, nil
}

func readSchemaVersion(document map[string]any, config *Config) error {
	value, ok := document["schema_version"]
	if !ok {
		return nil
	}
	version, ok := intValue(value)
	if !ok {
		return fmt.Errorf("Config schema_version must be an integer")
	}
	if version > SupportedSchemaVersion {
		return fmt.Errorf(
			"config schema version %d is newer than this binary supports (%d); upgrade goatuin",
			version,
			SupportedSchemaVersion,
		)
	}
	if version < SupportedSchemaVersion {
		return fmt.Errorf("Config schema_version must be %d", SupportedSchemaVersion)
	}
	config.SchemaVersion = version
	return nil
}

func requiredEndpoint(document map[string]any) (string, error) {
	value, ok := document["endpoint"]
	if !ok {
		return "", fmt.Errorf("Config is missing required key \"endpoint\"")
	}
	endpoint, ok := stringValue(value)
	if !ok {
		return "", fmt.Errorf("Config endpoint must be a string")
	}
	if strings.TrimSpace(endpoint) == "" {
		return "", fmt.Errorf("Config is missing required key \"endpoint\"")
	}
	return endpoint, nil
}

// readOptionalSecret parses and resolves a top-level secret, prefixing errors
// with "Config ".
func readOptionalSecret(document map[string]any, key string) (Secret, error) {
	value, ok := document[key]
	if !ok {
		return Secret{}, nil
	}
	secret, err := parseSecret(value, key)
	if err != nil {
		return Secret{}, fmt.Errorf("Config %s", err)
	}
	secret, err = resolveSecret(secret, key)
	if err != nil {
		return Secret{}, fmt.Errorf("Config %s", err)
	}
	return secret, nil
}

func parseRequest(raw any) (RequestConfig, error) {
	if raw == nil {
		return RequestConfig{}, nil
	}
	requestTable, ok := table(raw)
	if !ok {
		return RequestConfig{}, fmt.Errorf("Config [request] must be a table")
	}
	headers, _, err := parseHeaders(requestTable["headers"], "Config [request.headers] value")
	if err != nil {
		return RequestConfig{}, err
	}
	body, err := parseBody(requestTable["body"], "Config [request.body]")
	if err != nil {
		return RequestConfig{}, err
	}
	return RequestConfig{Headers: headers, Body: body}, nil
}

func parseWebTools(raw any) (WebToolsConfig, error) {
	if raw == nil {
		return WebToolsConfig{}, nil
	}
	webToolsTable, ok := table(raw)
	if !ok {
		return WebToolsConfig{}, fmt.Errorf("Config [web_tools] must be a table")
	}
	var webTools WebToolsConfig
	if value, ok := webToolsTable["web_search_provider"]; ok {
		provider, ok := stringValue(value)
		if !ok {
			return WebToolsConfig{}, fmt.Errorf("Config web_search_provider must be a string")
		}
		switch SearchProvider(provider) {
		case SearchProviderBrave, SearchProviderFirecrawl, SearchProviderSearxng,
			SearchProviderExa, SearchProviderTavily, SearchProviderDuckDuckGo:
			webTools.SearchProvider = SearchProvider(provider)
		default:
			return WebToolsConfig{}, fmt.Errorf(
				`Config web_search_provider must be one of "brave", "firecrawl", "searxng", "exa", "tavily", or "duckduckgo", got %q`,
				provider,
			)
		}
	}
	for _, entry := range []struct {
		key    string
		target *Secret
	}{
		{"brave_api_key", &webTools.BraveAPIKey},
		{"firecrawl_api_key", &webTools.FirecrawlAPIKey},
		{"exa_api_key", &webTools.ExaAPIKey},
		{"tavily_api_key", &webTools.TavilyAPIKey},
	} {
		value, ok := webToolsTable[entry.key]
		if !ok {
			continue
		}
		secret, err := parseSecret(value, entry.key)
		if err != nil {
			return WebToolsConfig{}, fmt.Errorf("Config %s", err)
		}
		secret, err = resolveSecret(secret, entry.key)
		if err != nil {
			return WebToolsConfig{}, fmt.Errorf("Config %s", err)
		}
		*entry.target = secret
	}
	if value, ok := webToolsTable["searxng_url"]; ok {
		url, ok := stringValue(value)
		if !ok || url == "" {
			return WebToolsConfig{}, fmt.Errorf("Config searxng_url must be a non-empty string")
		}
		if _, err := openaiendpoint.NewOptions(url, nil, nil, nil, "searxng"); err != nil {
			return WebToolsConfig{}, fmt.Errorf("Config searxng_url: %s", err)
		}
		webTools.SearxngURL = url
	}
	if !webTools.Enabled() {
		return WebToolsConfig{}, fmt.Errorf(
			"Config [web_tools] must include brave_api_key, firecrawl_api_key, exa_api_key, tavily_api_key, or searxng_url",
		)
	}
	if err := webTools.validateSearchCredential(); err != nil {
		return WebToolsConfig{}, err
	}
	return webTools, nil
}

// validateSearchCredential checks that the effective search provider has the
// credential it needs. It names the provider so a typo in one key is obvious.
func (webTools WebToolsConfig) validateSearchCredential() error {
	provider := webTools.EffectiveSearchProvider()
	required := func(configured bool, key string) error {
		if configured {
			return nil
		}
		return fmt.Errorf("Config web_search_provider %q requires %s", provider, key)
	}
	switch provider {
	case SearchProviderBrave:
		return required(webTools.BraveAPIKey.IsSet(), "brave_api_key")
	case SearchProviderFirecrawl:
		return required(webTools.FirecrawlAPIKey.IsSet(), "firecrawl_api_key")
	case SearchProviderSearxng:
		return required(webTools.SearxngURL != "", "searxng_url")
	case SearchProviderExa:
		return required(webTools.ExaAPIKey.IsSet(), "exa_api_key")
	case SearchProviderTavily:
		return required(webTools.TavilyAPIKey.IsSet(), "tavily_api_key")
	case SearchProviderDuckDuckGo:
		return nil
	}
	return nil
}

func readPromptFn(raw any) (PromptFn, error) {
	value, ok := stringValue(raw)
	if !ok || (value != string(PromptFnDefault) && value != string(PromptFnConcise)) {
		return "", fmt.Errorf(
			"Config prompt_fn must be %q or %q, got %q",
			PromptFnDefault,
			PromptFnConcise,
			fmt.Sprint(raw),
		)
	}
	return PromptFn(value), nil
}

func buildModels(raw any, globalEndpoint string, globalAPIKey Secret, request RequestConfig) ([]Model, error) {
	values, ok := array(raw)
	if !ok || len(values) == 0 {
		return nil, fmt.Errorf("Config needs at least one [[models]] entry")
	}

	models := make([]Model, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		model, err := buildModel(value, globalEndpoint, globalAPIKey, request, seen)
		if err != nil {
			return nil, err
		}
		seen[model.Alias] = true
		models = append(models, model)
	}
	return models, nil
}

func buildModel(raw any, globalEndpoint string, globalAPIKey Secret, request RequestConfig, seen map[string]bool) (Model, error) {
	entry, ok := table(raw)
	if !ok {
		return Model{}, fmt.Errorf("Config [[models]] entry must be a table")
	}

	alias, ok := stringValue(entry["alias"])
	if !ok || strings.TrimSpace(alias) == "" {
		return Model{}, fmt.Errorf("Config [[models]] entry is missing required key \"alias\"")
	}
	if seen[alias] {
		return Model{}, fmt.Errorf("Config [[models]] alias %q is duplicated", alias)
	}
	modelID, ok := stringValue(entry["model"])
	if !ok || strings.TrimSpace(modelID) == "" {
		return Model{}, fmt.Errorf(
			"Config [[models]] entry %q is missing required key \"model\"",
			alias,
		)
	}

	displayName := alias
	if value, ok := entry["name"]; ok {
		name, ok := stringValue(value)
		if !ok {
			return Model{}, modelError(alias, "name must be a string")
		}
		displayName = name
	}
	description := ""
	if value, ok := entry["description"]; ok {
		text, ok := stringValue(value)
		if !ok {
			return Model{}, modelError(alias, "description must be a string")
		}
		description = text
	}

	endpoint := globalEndpoint
	if value, ok := entry["endpoint"]; ok {
		text, ok := stringValue(value)
		if !ok || strings.TrimSpace(text) == "" {
			return Model{}, modelError(alias, "endpoint must be a non-empty string")
		}
		endpoint = text
	}

	protocol := ProtocolChatCompletions
	if value, ok := entry["protocol"]; ok {
		resolved, err := validateProtocol(value)
		if err != nil {
			return Model{}, modelError(alias, err.Error())
		}
		protocol = resolved
	}

	apiKey := globalAPIKey
	if value, ok := entry["api_key"]; ok {
		secret, err := parseSecret(value, "api_key")
		if err != nil {
			return Model{}, modelError(alias, err.Error())
		}
		secret, err = resolveSecret(secret, "api_key")
		if err != nil {
			return Model{}, modelError(alias, err.Error())
		}
		apiKey = secret
	}

	headers, hasHeaders, err := parseHeaders(entry["headers"], "header")
	if err != nil {
		return Model{}, modelError(alias, err.Error())
	}
	if !hasHeaders {
		headers = request.Headers
	}
	extraHeaders, _, err := parseHeaders(entry["extra_headers"], "extra header")
	if err != nil {
		return Model{}, modelError(alias, err.Error())
	}
	// Inject the adapter default auth only when the effective extra headers do
	// not already carry an authorization header (in any case spelling): an
	// explicit operator header wins, and injecting a second one then relying on
	// mergeHeaders would still be a needless template.
	if headers == nil && len(extraHeaders) > 0 && apiKey.IsSet() && !hasHeader(extraHeaders, "authorization") {
		headers = []openaiendpoint.Header{
			{Name: "authorization", Value: "Bearer " + openaiendpoint.Placeholder},
		}
	}
	headers = mergeHeaders(headers, extraHeaders)

	body, err := parseBody(entry["body"], "body")
	if err != nil {
		return Model{}, modelError(alias, err.Error())
	}
	if protocol == ProtocolChatCompletions {
		body = mergeBody(request.Body, body)
	} else if protocol == ProtocolResponses {
		// The Responses adapter owns these keys and refuses to build Options
		// when one is overridden. Validate here so a misconfigured model fails
		// boot with its alias instead of being silently dropped by
		// instance.ConfigBackend at runtime.
		if err := responses.CheckReservedFields(body); err != nil {
			return Model{}, modelError(alias, err.Error())
		}
	}

	var temperature *float64
	if value, ok := entry["temperature"]; ok {
		number, ok := floatValue(value)
		if !ok {
			return Model{}, modelError(alias, "temperature must be a number")
		}
		temperature = &number
	}

	var maxTokens *int
	if value, ok := entry["max_tokens"]; ok {
		number, ok := intValue(value)
		if !ok {
			return Model{}, modelError(alias, "max_tokens must be an integer")
		}
		if number <= 0 {
			return Model{}, modelError(alias, "max_tokens must be greater than 0")
		}
		maxTokens = &number
	}

	reasoning, err := parseReasoning(entry["reasoning"], "reasoning")
	if err != nil {
		return Model{}, modelError(alias, err.Error())
	}

	timeoutSeconds := 300
	if value, ok := entry["timeout_seconds"]; ok {
		seconds, ok := intValue(value)
		if !ok {
			return Model{}, modelError(alias, "timeout_seconds must be an integer")
		}
		if seconds <= 0 {
			return Model{}, modelError(alias, "timeout_seconds must be greater than 0")
		}
		timeoutSeconds = seconds
	}

	retries := 2
	if value, ok := entry["retries"]; ok {
		count, ok := intValue(value)
		if !ok {
			return Model{}, modelError(alias, "retries must be an integer")
		}
		if count < 0 {
			return Model{}, modelError(alias, "retries must be greater than or equal to 0")
		}
		retries = count
	}

	var key *string
	if apiKey.IsSet() {
		value := apiKey.Value()
		key = &value
	}
	options, err := openaiendpoint.NewOptions(endpoint, key, headers, body, modelID)
	if err != nil {
		return Model{}, modelError(alias, err.Error())
	}

	return Model{
		Alias:          alias,
		Name:           displayName,
		Description:    description,
		ModelID:        modelID,
		Endpoint:       endpoint,
		APIKey:         apiKey,
		Protocol:       protocol,
		Headers:        headers,
		Body:           body,
		Temperature:    temperature,
		MaxTokens:      maxTokens,
		Reasoning:      reasoning,
		TimeoutSeconds: timeoutSeconds,
		Retries:        retries,
		Options:        options,
	}, nil
}

func resolveDefaultModel(raw any, modelList []Model) (string, error) {
	if raw == nil {
		return modelList[0].Alias, nil
	}
	alias, ok := stringValue(raw)
	if !ok {
		return "", fmt.Errorf("Config default_model must be a string")
	}
	for _, model := range modelList {
		if model.Alias == alias {
			return alias, nil
		}
	}
	return "", fmt.Errorf("default_model %q does not match any [[models]] alias", alias)
}

// modelError wraps a per-model detail with the operator-facing prefix the
// blueprint requires.
func modelError(alias, detail string) error {
	return fmt.Errorf("Invalid config for model %q: %s", alias, detail)
}
