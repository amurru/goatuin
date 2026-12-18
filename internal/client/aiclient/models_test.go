package aiclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchModels(t *testing.T) {
	const body = `{"models":[{"alias":"a","name":"A <b>","description":"d & e"}],"default":"a"}`
	var received *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r
		io.WriteString(w, body)
	}))
	defer server.Close()

	client := &Client{Endpoint: mustURL(t, server.URL+"/ai"), Token: "tok"}
	list, err := client.FetchModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if received.URL.Path != "/ai/api/cli/models" || received.Method != http.MethodGet {
		t.Fatalf("request = %s %s", received.Method, received.URL.Path)
	}
	if received.Header.Get("Authorization") != "Bearer tok" {
		t.Errorf("Authorization = %q", received.Header.Get("Authorization"))
	}
	if len(list.Models) != 1 || list.Models[0].Alias != "a" || list.Models[0].Name != "A <b>" || list.Models[0].Description != "d & e" {
		t.Fatalf("list = %#v", list)
	}
	if list.Default != "a" {
		t.Fatalf("default = %q", list.Default)
	}
}

func TestFetchModelsErrors(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		want   string
	}{
		"status":    {http.StatusInternalServerError, "", "model list request failed (500 Internal Server Error)"},
		"malformed": {http.StatusOK, "nope", "failed to parse model list"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()

			client := &Client{Endpoint: mustURL(t, server.URL)}
			_, err := client.FetchModels(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
