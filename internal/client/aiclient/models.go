package aiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/amurru/goatuin/internal/protocol/wire"
)

// ModelsTimeout is upstream's 10-second cap on the model list request.
const ModelsTimeout = 10 * time.Second

// FetchModels lists the models the server serves. It is sent authenticated:
// a server may show feature-gated models only to entitled users.
func (c *Client) FetchModels(ctx context.Context) (wire.ModelList, error) {
	endpoint, err := APIURL(c.Endpoint, "api/cli/models")
	if err != nil {
		return wire.ModelList{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, ModelsTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return wire.ModelList{}, err
	}
	request.Header.Set("User-Agent", UserAgent)
	if c.Token != "" {
		request.Header.Set("Authorization", "Bearer "+c.Token)
	}

	response, err := c.httpClient().Do(request)
	if err != nil {
		return wire.ModelList{}, fmt.Errorf("failed to fetch model list: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode > 299 {
		return wire.ModelList{}, fmt.Errorf("model list request failed (%s)", response.Status)
	}

	var list wire.ModelList
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
		return wire.ModelList{}, fmt.Errorf("failed to parse model list: %w", err)
	}
	return list, nil
}
