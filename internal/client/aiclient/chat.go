package aiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	clientctx "github.com/amurru/goatuin/internal/client/context"
)

// AgentAtuinVersion is the Atuin release this agent was cut from. The server
// reads the client's version from the `atuin/<version>` User-Agent token and
// tailors its system prompt to what that release supports; with no token it
// would tell the model the user runs an unknown, outdated Atuin.
const AgentAtuinVersion = "18.24.8"

// AgentVersion is this port's client version token. The server does not read
// it, so it stays a protocol-generation marker rather than the product
// version.
const AgentVersion = "0.1.0"

// UserAgent is the upstream User-Agent shape: atuin/<version> atuin-ai/<version>.
const UserAgent = "atuin/" + AgentAtuinVersion + " atuin-ai/" + AgentVersion

// SkillSummary is the metadata the server receives for one discovered skill.
type SkillSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ChatRequest is one turn's request payload.
type ChatRequest struct {
	// Messages is the projected conversation (see internal/client/conversation).
	Messages []any
	// SessionID continues a server session; empty starts a new one.
	SessionID string
	// Capabilities are the client-side tools this invocation can run.
	Capabilities []string
	// InvocationID is unique per CLI invocation.
	InvocationID string
	// Model is the server model alias; empty uses the server default.
	Model string
	// Context is the machine identity sent in the opening request.
	Context clientctx.Client
	// SendCwd includes the working directory in the context.
	SendCwd bool
	// LastCommand is the already-formatted previous history entry.
	LastCommand *string
	// Skills and SkillsOverflow ride along when skills were discovered.
	Skills         []SkillSummary
	SkillsOverflow string
}

// Client talks to one Atuin AI server.
type Client struct {
	Endpoint *url.URL
	// Token is the bearer token; empty sends no Authorization header.
	Token string
	// HTTP is the transport; nil uses http.DefaultClient (no timeout, like
	// upstream's reqwest::Client::new()).
	HTTP *http.Client
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// APIURL appends path to endpoint, keeping any path prefix it has:
// https://host/ai and api/cli/chat make https://host/ai/api/cli/chat, where
// url.JoinPath-style resolution would drop ai. A trailing slash is dropped and
// the query string is kept.
func APIURL(endpoint *url.URL, path string) (*url.URL, error) {
	if endpoint == nil {
		return nil, errors.New("no endpoint configured")
	}
	joined := *endpoint
	base := strings.TrimSuffix(joined.Path, "/")
	joined.Path = base + "/" + path
	joined.RawPath = ""
	return &joined, nil
}

// StreamEvent is one result from Chat: a frame or an error.
type StreamEvent struct {
	Frame Frame
	Err   error
}

// marshalNoEscape encodes like serde_json: no HTML escaping, and no trailing
// newline.
func marshalNoEscape(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

type chatBody struct {
	Messages     []any             `json:"messages"`
	Context      clientctx.Payload `json:"context"`
	Config       chatConfig        `json:"config"`
	InvocationID string            `json:"invocation_id"`
	SessionID    string            `json:"session_id,omitempty"`
}

// chatConfig field order matches upstream's JSON map construction:
// capabilities, skills, skills_overflow, model.
type chatConfig struct {
	Capabilities   []string       `json:"capabilities"`
	Skills         []SkillSummary `json:"skills,omitempty"`
	SkillsOverflow string         `json:"skills_overflow,omitempty"`
	Model          string         `json:"model,omitempty"`
}

// Chat sends one turn and streams its frames. The returned channel is closed
// when the stream ends; frames after done or error are not delivered. Cancel
// ctx to abort the request.
func (c *Client) Chat(ctx context.Context, request ChatRequest) <-chan StreamEvent {
	events := make(chan StreamEvent)
	go func() {
		defer close(events)
		send := func(event StreamEvent) bool {
			select {
			case events <- event:
				return true
			case <-ctx.Done():
				return false
			}
		}

		endpoint, err := APIURL(c.Endpoint, "api/cli/chat")
		if err != nil {
			send(StreamEvent{Err: err})
			return
		}

		messages := request.Messages
		if messages == nil {
			messages = []any{}
		}
		capabilities := request.Capabilities
		if capabilities == nil {
			capabilities = []string{}
		}
		body := chatBody{
			Messages: messages,
			Context:  request.Context.JSON(request.SendCwd, request.LastCommand),
			Config: chatConfig{
				Capabilities:   capabilities,
				Skills:         request.Skills,
				SkillsOverflow: request.SkillsOverflow,
				Model:          request.Model,
			},
			InvocationID: request.InvocationID,
			SessionID:    request.SessionID,
		}
		payload, err := marshalNoEscape(body)
		if err != nil {
			send(StreamEvent{Err: fmt.Errorf("encode chat request: %w", err)})
			return
		}

		httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), strings.NewReader(string(payload)))
		if err != nil {
			send(StreamEvent{Err: err})
			return
		}
		httpRequest.Header.Set("Accept", "text/event-stream")
		httpRequest.Header.Set("Content-Type", "application/json")
		httpRequest.Header.Set("User-Agent", UserAgent)
		if c.Token != "" {
			httpRequest.Header.Set("Authorization", "Bearer "+c.Token)
		}

		response, err := c.httpClient().Do(httpRequest)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			send(StreamEvent{Err: fmt.Errorf("Failed to send SSE request: %w", err)})
			return
		}
		defer response.Body.Close()

		if response.StatusCode == http.StatusUnauthorized {
			if c.Token == "" {
				send(StreamEvent{Err: errors.New("The endpoint requires authentication. Set api_token in ai.toml.")})
			} else {
				send(StreamEvent{Err: errors.New("The endpoint rejected the API token. Check api_token in ai.toml.")})
			}
			return
		}
		if response.StatusCode < 200 || response.StatusCode > 299 {
			body, _ := io.ReadAll(response.Body)
			send(StreamEvent{Err: fmt.Errorf("SSE request failed (%s): %s", response.Status, strings.TrimSpace(string(body)))})
			return
		}

		if sessionID := response.Header.Get("x-atuin-ai-session-id"); sessionID != "" {
			if !send(StreamEvent{Frame: SessionIdentity(sessionID)}) {
				return
			}
		}

		decoder := NewDecoder(response.Body)
		for {
			frame, err := decoder.Next()
			if err != nil {
				if errors.Is(err, io.EOF) || ctx.Err() != nil {
					return
				}
				send(StreamEvent{Err: fmt.Errorf("SSE error: %w", err)})
				return
			}
			if !send(StreamEvent{Frame: frame}) {
				return
			}
			switch frame.(type) {
			case Done, StreamError:
				return
			}
		}
	}()
	return events
}
