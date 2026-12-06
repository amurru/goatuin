package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/instance"
)

// scopeWithCatalog builds the minimum request scope the models handler reads:
// the captured instance snapshot. The server shell supplies the rest in
// production.
func scopeWithCatalog(catalog models.Catalog) *Scope {
	return &Scope{Snapshot: Snapshot{Instance: instance.New(catalog, nil)}}
}

// TestModelsServesCatalog pins the wire contract: 200 application/json, key
// order models-then-default, entry key order alias/name/description, no
// trailing newline, and literal HTML characters.
func TestModelsServesCatalog(t *testing.T) {
	elixirMirror := models.Catalog{
		Models: []models.ModelAlias{
			{
				Alias:        "canned",
				DisplayName:  "Canned Model",
				Description:  "The fake upstream",
				VisibleInCLI: true,
			},
			{
				Alias:        "missing",
				DisplayName:  "Missing Model",
				Description:  "The upstream 404s this one",
				VisibleInCLI: true,
			},
		},
		DefaultAlias: "canned",
	}

	cases := []struct {
		name    string
		catalog models.Catalog
		want    string
	}{
		{
			name:    "two-model Elixir mirror",
			catalog: elixirMirror,
			want:    `{"models":[{"alias":"canned","name":"Canned Model","description":"The fake upstream"},{"alias":"missing","name":"Missing Model","description":"The upstream 404s this one"}],"default":"canned"}`,
		},
		{
			name: "HTML-unsafe characters stay literal",
			catalog: models.Catalog{
				Models: []models.ModelAlias{{
					Alias:        "unsafe",
					DisplayName:  "Unsafe <Model>",
					Description:  "a < b && c > d",
					VisibleInCLI: true,
				}},
				DefaultAlias: "unsafe",
			},
			want: `{"models":[{"alias":"unsafe","name":"Unsafe <Model>","description":"a < b && c > d"}],"default":"unsafe"}`,
		},
		{
			name: "invisible entries filtered and visible order preserved",
			catalog: models.Catalog{
				Models: []models.ModelAlias{
					{
						Alias:        "first",
						DisplayName:  "First",
						Description:  "First description",
						VisibleInCLI: true,
					},
					{
						Alias:        "hidden",
						DisplayName:  "Hidden",
						Description:  "Must not appear",
						VisibleInCLI: false,
					},
					{
						Alias:        "second",
						DisplayName:  "Second",
						Description:  "Second description",
						VisibleInCLI: true,
					},
				},
				DefaultAlias: "first",
			},
			want: `{"models":[{"alias":"first","name":"First","description":"First description"},{"alias":"second","name":"Second","description":"Second description"}],"default":"first"}`,
		},
		{
			name:    "empty catalog",
			catalog: models.Catalog{},
			want:    `{"models":[],"default":""}`,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, RouteModels, nil)

			NewModels().ServeModels(recorder, request, scopeWithCatalog(testCase.catalog))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
			}
			if contentType := recorder.Header().Get("Content-Type"); contentType != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", contentType)
			}
			if body := recorder.Body.String(); body != testCase.want {
				t.Fatalf("body = %q, want %q", body, testCase.want)
			}
		})
	}
}

// TestModelsRouteServesCatalog exercises the full server shell (routing, auth
// open because no token is configured, and scope capture) with a StaticSource,
// proving GET /api/cli/models reaches the handler.
func TestModelsRouteServesCatalog(t *testing.T) {
	const configTOML = `
endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "canned"
name = "Canned Model"
description = "The fake upstream"
model = "canned"

[[models]]
alias = "missing"
name = "Missing Model"
description = "The upstream 404s this one"
model = "missing"
`
	const want = `{"models":[{"alias":"canned","name":"Canned Model","description":"The fake upstream"},{"alias":"missing","name":"Missing Model","description":"The upstream 404s this one"}],"default":"canned"}`

	source := NewStaticSource(mustSnapshot(t, configTOML))
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Models = NewModels()
	})

	recorder := perform(server, http.MethodGet, RouteModels, "", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want %d", RouteModels, recorder.Code, http.StatusOK)
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", contentType)
	}
	if body := recorder.Body.String(); body != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
}
