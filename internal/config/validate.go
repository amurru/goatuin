package config

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/amurru/goatuin/internal/provider/openaiendpoint"
)

// table coerces a decoded TOML value to a table.
func table(value any) (map[string]any, bool) {
	table, ok := value.(map[string]any)
	return table, ok
}

// array coerces a decoded TOML array to []any. go-toml/v2 normally yields
// []any, but []map[string]any is handled too so the loader is not coupled to
// one internal representation.
func array(value any) ([]any, bool) {
	switch values := value.(type) {
	case []any:
		return values, true
	case []map[string]any:
		converted := make([]any, len(values))
		for index, item := range values {
			converted[index] = item
		}
		return converted, true
	default:
		return nil, false
	}
}

// intValue coerces a decoded TOML integer (int64) to int.
func intValue(value any) (int, bool) {
	number, ok := value.(int64)
	if !ok {
		return 0, false
	}
	return int(number), true
}

// floatValue coerces a decoded TOML number to float64.
func floatValue(value any) (float64, bool) {
	switch number := value.(type) {
	case int64:
		return float64(number), true
	case float64:
		return number, true
	default:
		return 0, false
	}
}

func stringValue(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

func boolValue(value any) (bool, bool) {
	flag, ok := value.(bool)
	return flag, ok
}

func sortedKeys(table map[string]any) []string {
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// parseHeaders converts a TOML header table into an ordered header list sorted
// by name. present is false when the key is absent, which lets the model loader
// distinguish "inherit the global table" from "explicitly empty".
func parseHeaders(raw any, location string) (headers []openaiendpoint.Header, present bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	table, ok := table(raw)
	if !ok {
		return nil, true, fmt.Errorf("%s must be a table", location)
	}
	headers = make([]openaiendpoint.Header, 0, len(table))
	for _, name := range sortedKeys(table) {
		value, ok := stringValue(table[name])
		if !ok {
			return nil, true, fmt.Errorf("%s %q must be a string", location, name)
		}
		headers = append(headers, openaiendpoint.Header{Name: name, Value: value})
	}
	return headers, true, nil
}

// parseBody converts arbitrary TOML values to ordered JSON fields. Nested
// tables become plain maps (JSON encodes their keys deterministically); the
// top-level field order is sorted so snapshot bytes are stable.
func parseBody(raw any, location string) ([]openaiendpoint.Field, error) {
	if raw == nil {
		return nil, nil
	}
	table, ok := table(raw)
	if !ok {
		return nil, fmt.Errorf("%s must be a table", location)
	}
	fields := make([]openaiendpoint.Field, 0, len(table))
	for _, name := range sortedKeys(table) {
		fields = append(fields, openaiendpoint.Field{Name: name, Value: toJSONValue(table[name])})
	}
	return fields, nil
}

// toJSONValue normalizes decoded TOML values into values encoding/json can
// render faithfully.
func toJSONValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		converted := make(map[string]any, len(value))
		for key, item := range value {
			converted[key] = toJSONValue(item)
		}
		return converted
	case []any:
		converted := make([]any, len(value))
		for index, item := range value {
			converted[index] = toJSONValue(item)
		}
		return converted
	case time.Time:
		return value.Format(time.RFC3339Nano)
	case fmt.Stringer:
		// go-toml's LocalDate/LocalTime/LocalDateTime implement Stringer and
		// have no natural JSON form.
		return value.String()
	default:
		return value
	}
}

// mergeBody combines the global extra body with a per-model body; the model
// wins on a duplicate name. Output order is sorted.
func mergeBody(base, override []openaiendpoint.Field) []openaiendpoint.Field {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	merged := make(map[string]openaiendpoint.Field, len(base)+len(override))
	for _, field := range base {
		merged[field.Name] = field
	}
	for _, field := range override {
		merged[field.Name] = field
	}
	names := make([]string, 0, len(merged))
	for name := range merged {
		names = append(names, name)
	}
	sort.Strings(names)
	fields := make([]openaiendpoint.Field, len(names))
	for index, name := range names {
		fields[index] = merged[name]
	}
	return fields
}

// mergeHeaders combines the effective header table with extra headers into one
// entry per header name, sorted by name for a stable wire order. Header names
// are matched case-insensitively and the extra header wins, matching mergeBody
// ("explicit operator value wins"). Without the map, a header configured in
// both places - for example an Authorization override in extra_headers - would
// be sent twice.
func mergeHeaders(base, extra []openaiendpoint.Header) []openaiendpoint.Header {
	if len(base) == 0 && len(extra) == 0 {
		// Preserve nil (adapter default) versus an explicitly empty table
		// (operator wants no default headers). An empty extra_headers table
		// must not suppress the default on its own.
		return base
	}
	merged := make(map[string]openaiendpoint.Header, len(base)+len(extra))
	for _, header := range base {
		merged[strings.ToLower(header.Name)] = header
	}
	for _, header := range extra {
		merged[strings.ToLower(header.Name)] = header
	}
	headers := make([]openaiendpoint.Header, 0, len(merged))
	for _, header := range merged {
		headers = append(headers, header)
	}
	sort.SliceStable(headers, func(i, j int) bool {
		return headers[i].Name < headers[j].Name
	})
	return headers
}

// hasHeader reports whether headers already carries name in any case spelling.
// It guards the default Authorization injection so an explicit extra_headers
// Authorization is the only one sent (not merely the one that survives the
// merge).
func hasHeader(headers []openaiendpoint.Header, name string) bool {
	for _, header := range headers {
		if strings.EqualFold(header.Name, name) {
			return true
		}
	}
	return false
}

// parseReasoning decodes the reasoning = { effort, summary } table.
func parseReasoning(raw any, location string) (*Reasoning, error) {
	if raw == nil {
		return nil, nil
	}
	table, ok := table(raw)
	if !ok {
		return nil, fmt.Errorf("%s must be a table", location)
	}
	reasoning := &Reasoning{}
	if value, ok := table["effort"]; ok {
		effort, ok := stringValue(value)
		if !ok {
			return nil, fmt.Errorf("%s effort must be a string", location)
		}
		reasoning.Effort = effort
	}
	if value, ok := table["summary"]; ok {
		summary, ok := stringValue(value)
		if !ok {
			return nil, fmt.Errorf("%s summary must be a string", location)
		}
		reasoning.Summary = summary
	}
	return reasoning, nil
}

// validateProtocol checks the per-model protocol value.
func validateProtocol(raw any) (Protocol, error) {
	value, ok := stringValue(raw)
	if !ok {
		return "", fmt.Errorf("protocol must be %q or %q", ProtocolChatCompletions, ProtocolResponses)
	}
	switch Protocol(value) {
	case ProtocolChatCompletions:
		return ProtocolChatCompletions, nil
	case ProtocolResponses:
		return ProtocolResponses, nil
	default:
		return "", fmt.Errorf(
			"protocol must be %q or %q, got %q",
			ProtocolChatCompletions,
			ProtocolResponses,
			value,
		)
	}
}

// validateAdmin inspects the [admin] table over the defaults.
func validateAdmin(raw any, admin AdminConfig) (AdminConfig, error) {
	if raw == nil {
		return admin, nil
	}
	table, ok := table(raw)
	if !ok {
		return admin, fmt.Errorf("Config [admin] must be a table")
	}
	if value, ok := table["enabled"]; ok {
		enabled, ok := boolValue(value)
		if !ok {
			return admin, fmt.Errorf("Config admin.enabled must be a boolean")
		}
		admin.Enabled = enabled
	}
	if value, ok := table["prefix"]; ok {
		prefix, ok := stringValue(value)
		if !ok {
			return admin, fmt.Errorf("Config admin.prefix must be a string")
		}
		if prefix == "" || prefix[0] != '/' {
			return admin, fmt.Errorf("Config admin.prefix must start with \"/\"")
		}
		admin.Prefix = prefix
	}
	if value, ok := table["session_ttl_hours"]; ok {
		hours, ok := intValue(value)
		if !ok {
			return admin, fmt.Errorf("Config admin.session_ttl_hours must be an integer")
		}
		if hours <= 0 {
			return admin, fmt.Errorf("Config admin.session_ttl_hours must be greater than 0")
		}
		admin.SessionTTLHours = hours
	}
	return admin, nil
}

// validateInspector inspects the [inspector] table over the defaults.
func validateInspector(raw any, inspector InspectorConfig) (InspectorConfig, error) {
	if raw == nil {
		return inspector, nil
	}
	table, ok := table(raw)
	if !ok {
		return inspector, fmt.Errorf("Config [inspector] must be a table")
	}
	if value, ok := table["content"]; ok {
		content, ok := stringValue(value)
		if !ok || (content != "full" && content != "off") {
			return inspector, fmt.Errorf(
				"Config inspector.content must be %q or %q, got %q",
				"full", "off", fmt.Sprint(value),
			)
		}
		inspector.Content = content
	}
	if value, ok := table["max_payload_bytes"]; ok {
		bytes, ok := intValue(value)
		if !ok {
			return inspector, fmt.Errorf("Config inspector.max_payload_bytes must be an integer")
		}
		if bytes <= 0 {
			return inspector, fmt.Errorf("Config inspector.max_payload_bytes must be greater than 0")
		}
		inspector.MaxPayloadBytes = bytes
	}
	return inspector, nil
}

// validateLog inspects the [log] table over the defaults.
func validateLog(raw any, log LogConfig) (LogConfig, error) {
	if raw == nil {
		return log, nil
	}
	table, ok := table(raw)
	if !ok {
		return log, fmt.Errorf("Config [log] must be a table")
	}
	if value, ok := table["level"]; ok {
		level, ok := stringValue(value)
		if !ok || !oneOf(level, "debug", "info", "warn", "error") {
			return log, fmt.Errorf(
				"Config log.level must be one of \"debug\", \"info\", \"warn\", or \"error\", got %q",
				fmt.Sprint(value),
			)
		}
		log.Level = level
	}
	if value, ok := table["format"]; ok {
		format, ok := stringValue(value)
		if !ok || (format != "json" && format != "text") {
			return log, fmt.Errorf(
				"Config log.format must be %q or %q, got %q",
				"json", "text", fmt.Sprint(value),
			)
		}
		log.Format = format
	}
	return log, nil
}

func oneOf(value string, options ...string) bool {
	for _, option := range options {
		if value == option {
			return true
		}
	}
	return false
}
