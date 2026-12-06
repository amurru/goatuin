package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/amurru/goatuin/internal/domain/models"
)

// modelEntry is one catalog entry in the models response. The field order is
// the wire contract: alias, name, description (decision D7).
type modelEntry struct {
	Alias       string `json:"alias"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// modelsResponse is the GET /api/cli/models body. The field order is the wire
// contract: models, then default (decision D7).
type modelsResponse struct {
	Models  []modelEntry `json:"models"`
	Default string       `json:"default"`
}

// Models serves GET /api/cli/models. It renders the request's captured catalog
// verbatim: every entry visible in the CLI, in catalog order, with the
// configured default alias. It is immutable and safe for concurrent use.
type Models struct{}

// NewModels builds the models handler.
func NewModels() Models {
	return Models{}
}

// ServeModels writes the catalog as JSON. The scope carries the snapshot
// captured at admission, so the handler neither re-captures it nor reads
// configuration a second time.
func (Models) ServeModels(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
	catalog := scopeCatalog(scope)
	entries := make([]modelEntry, 0, len(catalog.Models))
	for index := range catalog.Models {
		model := &catalog.Models[index]
		if !model.VisibleInCLI {
			continue
		}
		entries = append(entries, modelEntry{
			Alias:       model.Alias,
			Name:        model.DisplayName,
			Description: model.Description,
		})
	}

	// json.Encoder appends a newline; the wire contract has none, so encode
	// into a buffer and trim it. SetEscapeHTML(false) keeps <, >, and & literal.
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	// Encoding strings and a slice of strings cannot fail.
	_ = encoder.Encode(modelsResponse{Models: entries, Default: catalog.DefaultAlias})
	payload := bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'})

	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(payload)
}

// scopeCatalog returns the serving catalog from the request scope. The instance
// catalog is authoritative; the config catalog is a defensive fallback for a
// scope assembled without an instance.
func scopeCatalog(scope *Scope) models.Catalog {
	if scope == nil {
		return models.Catalog{}
	}
	if scope.Instance != nil {
		return scope.Instance.Catalog()
	}
	if scope.Config != nil {
		return scope.Config.Catalog()
	}
	return models.Catalog{}
}
