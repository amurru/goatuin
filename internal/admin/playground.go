package admin

// Chat playground (P3-09): the admin page that lists, creates, resumes, and
// deletes persisted conversations and sends each turn through the *same*
// controller as POST /api/cli/chat.
//
// The playground is a browser client of the stateless chat protocol: every
// send posts the full persisted transcript, and the controller is invoked
// in-process with a request object that declares no capabilities. The tool
// list is therefore suggest_command plus the operator's server-side web tools
// (server tools are capability-independent) and never a client tool. The model
// picker lists the whole catalog (D24); the accepted residual - a compromised
// admin session can drive upstream spend on any model - is an admin-trust
// consequence documented for the README security notes (P4-04).
//
// Persistence: the Playground store port is role/content rows, so the
// transcript is the durable state. The stable chat session id is derived from
// the persisted conversation row (it survives restarts and is shared by every
// turn of the conversation), and the per-turn invocation id is generated fresh
// and persisted on the turn's request_log row by the inspector recorder
// together with the model alias and usage - the same recorder path CLI turns
// use. The scope's route label ("playground") reaches the same row through
// instance.RequestEvent.Route.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	appconfig "github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/domain/prompt"
	"github.com/amurru/goatuin/internal/httpapi"
	"github.com/amurru/goatuin/internal/protocol/uuid"
	"github.com/amurru/goatuin/internal/store"
)

const (
	// conversationTitleLimit bounds the conversation title derived from the
	// first user message (the store has no separate title update, so the
	// title is fixed when the conversation is created).
	conversationTitleLimit = 80
	// maxPlaygroundConversations bounds the sidebar query work per page.
	maxPlaygroundConversations = 100
)

// playgroundModel is one row of the model picker. D24: every catalog model is
// selectable, visible-in-CLI or not.
type playgroundModel struct {
	Alias    string
	Name     string
	Selected bool
}

// playgroundModels renders the full catalog for the picker, marking the
// operator's default alias.
func playgroundModels(cfg *appconfig.Config) []playgroundModel {
	if cfg == nil {
		return nil
	}
	catalog := cfg.Catalog()
	views := make([]playgroundModel, 0, len(catalog.Models))
	for _, model := range catalog.Models {
		views = append(views, playgroundModel{
			Alias:    model.Alias,
			Name:     model.DisplayName,
			Selected: model.Alias == catalog.DefaultAlias,
		})
	}
	return views
}

// getPlayground renders the conversation sidebar and the selected transcript.
// ?conversation=<id> resumes one conversation, ?conversation=0 starts a new
// one, and an absent parameter resumes the most recently updated one.
func (app *App) getPlayground(writer http.ResponseWriter, request *http.Request, session store.AdminSession) {
	data, err := app.baseData(request, session, "Playground")
	if err != nil {
		app.internalError(writer, request, err)
		return
	}

	conversations, err := app.store.ListConversations(request.Context())
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	if len(conversations) > maxPlaygroundConversations {
		conversations = conversations[:maxPlaygroundConversations]
	}
	views := make([]conversationView, 0, len(conversations))
	for _, conversation := range conversations {
		views = append(views, conversationView{Conversation: conversation})
	}
	data.Conversations = views

	cfg := app.currentConfig()
	data.Models = playgroundModels(cfg)

	selectedID := int64(0)
	if raw, present := request.URL.Query()["conversation"]; present {
		if parsed, parseErr := strconv.ParseInt(raw[0], 10, 64); parseErr == nil && parsed > 0 {
			selectedID = parsed
		}
	} else if len(conversations) > 0 {
		selectedID = conversations[0].ID
	}

	if selectedID > 0 {
		conversation, messages, err := app.store.GetConversation(request.Context(), selectedID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			data.Error = "Conversation not found."
		case err != nil:
			app.internalError(writer, request, err)
			return
		default:
			data.Selected = &conversationView{Conversation: conversation, Messages: messages}
		}
	}

	app.render(writer, request, http.StatusOK, "playground", data)
}

// postPlaygroundChat runs one turn and streams it to the browser.
//
// It assembles the request the CLI controller expects (full transcript, no
// capabilities, the operator's model catalog), persists the user message
// before the turn, and persists the assistant's final text when the controller
// returns. Model alias and usage are persisted by the turn's inspector
// recorder, exactly as for a CLI turn.
func (app *App) postPlaygroundChat(writer http.ResponseWriter, request *http.Request, _ store.AdminSession) {
	if app.chat == nil || app.snapshot == nil {
		writePlaygroundError(writer, http.StatusServiceUnavailable, "unavailable",
			"The chat controller is not wired in this deployment.")
		return
	}

	message := strings.TrimSpace(request.PostFormValue("message"))
	if message == "" {
		writePlaygroundError(writer, http.StatusBadRequest, "invalid_request",
			"Enter a message before sending.")
		return
	}

	snapshot := app.snapshot()
	if snapshot.Config == nil || snapshot.Instance == nil {
		writePlaygroundError(writer, http.StatusServiceUnavailable, "unavailable",
			"No serving configuration is loaded.")
		return
	}

	modelAlias := request.PostFormValue("model")
	if _, ok := snapshot.Config.LookupModel(modelAlias); !ok {
		modelAlias = snapshot.Config.DefaultModel
	}

	conversationID, _ := strconv.ParseInt(request.PostFormValue("conversation_id"), 10, 64)
	var (
		conversation store.PlaygroundConversation
		err          error
	)
	if conversationID > 0 {
		conversation, _, err = app.store.GetConversation(request.Context(), conversationID)
		if errors.Is(err, store.ErrNotFound) {
			writePlaygroundError(writer, http.StatusNotFound, "not_found", "Conversation not found.")
			return
		}
	} else {
		conversation, err = app.store.CreateConversation(request.Context(), conversationTitle(message))
	}
	if err != nil {
		app.playgroundInternalError(writer, err)
		return
	}

	if _, err := app.store.AppendMessage(request.Context(), store.PlaygroundMessage{
		ConversationID: conversation.ID,
		Role:           "user",
		Content:        message,
	}); err != nil {
		app.playgroundInternalError(writer, err)
		return
	}

	// The whole prior transcript goes back over the stateless protocol; the
	// just-appended user message is part of it.
	_, history, err := app.store.GetConversation(request.Context(), conversation.ID)
	if err != nil {
		app.playgroundInternalError(writer, err)
		return
	}

	params := map[string]any{
		"messages": transcriptParams(history),
		// No capabilities: server tools stay registered, client tools do not
		// appear.
		"config":        map[string]any{"model": modelAlias},
		"session_id":    conversationSessionID(conversation.ID),
		"invocation_id": uuid.Generate(),
	}

	started := app.now()
	scope := &httpapi.Scope{
		Snapshot:    snapshot,
		TraceID:     uuid.Generate(),
		AppVersion:  httpapi.ClientVersion(request.UserAgent()),
		CurrentDate: prompt.FormatDate(started),
		StartedAt:   started,
		Params:      params,
		Route:       "playground",
	}

	// Headers must be set before the controller writes its SSE header block.
	// The title is query-escaped: HTTP header values are not a Unicode-safe
	// channel.
	writer.Header().Set("X-Playground-Conversation-ID", strconv.FormatInt(conversation.ID, 10))
	writer.Header().Set("X-Playground-Conversation-Title", url.QueryEscape(conversation.Title))

	capture := &playgroundCapture{ResponseWriter: writer}
	app.chat.ServeChat(capture, request, scope)

	reply := strings.TrimSpace(capture.text.String())
	if reply == "" {
		return
	}
	// The client may already be gone (the driver deliberately drains after a
	// disconnect), so the persistence write must not inherit the request's
	// cancellation.
	if _, err := app.store.AppendMessage(context.WithoutCancel(request.Context()), store.PlaygroundMessage{
		ConversationID: conversation.ID,
		Role:           "assistant",
		Content:        reply,
	}); err != nil {
		app.logger.Error("playground: persist assistant reply", "error", err)
	}
}

// postPlaygroundDelete removes one conversation and returns to the playground.
func (app *App) postPlaygroundDelete(writer http.ResponseWriter, request *http.Request, _ store.AdminSession) {
	conversationID, err := strconv.ParseInt(request.PostFormValue("conversation_id"), 10, 64)
	if err != nil || conversationID <= 0 {
		app.renderNotFound(writer, request)
		return
	}
	if err := app.store.DeleteConversation(request.Context(), conversationID); err != nil {
		app.internalError(writer, request, err)
		return
	}
	http.Redirect(writer, request, app.path("/playground"), http.StatusSeeOther)
}

// transcriptParams projects persisted messages onto the chat protocol's
// messages array. Only user/assistant rows are conversation; the store is the
// only writer, but an unknown role is skipped rather than sent upstream. The
// list is []any (not []map[string]any): the controller's decoders see the same
// shapes encoding/json produces.
func transcriptParams(messages []store.PlaygroundMessage) []any {
	params := make([]any, 0, len(messages))
	for _, message := range messages {
		switch message.Role {
		case "user", "assistant":
			params = append(params, map[string]any{
				"role":    message.Role,
				"content": message.Content,
			})
		}
	}
	return params
}

// conversationSessionID derives the stable chat session id for a conversation.
// The store's Playground port is role/content rows only (no session column),
// so the id is derived from the persisted conversation row: it survives a
// restart and every turn of the conversation shares it, which is the identity
// the CLI's session_id carries.
func conversationSessionID(conversationID int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("goatuin-playground-session:%d", conversationID)))
	raw := sum[:16]
	raw[6] = raw[6]&0x0f | 0x40 // version nibble: shape only, no time dependency
	raw[8] = raw[8]&0x3f | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(raw[0:4]),
		hex.EncodeToString(raw[4:6]),
		hex.EncodeToString(raw[6:8]),
		hex.EncodeToString(raw[8:10]),
		hex.EncodeToString(raw[10:16]),
	)
}

// conversationTitle turns the first user message into a bounded single-line
// title.
func conversationTitle(message string) string {
	title := strings.Join(strings.Fields(message), " ")
	runes := []rune(title)
	if len(runes) <= conversationTitleLimit {
		return title
	}
	return string(runes[:conversationTitleLimit]) + "..."
}

// writePlaygroundError answers the fetch-driven chat route with the CLI's
// JSON error shape so the browser can render a banner (the delete route
// navigates and uses the styled pages instead).
func writePlaygroundError(writer http.ResponseWriter, status int, code, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]string{"error": code, "message": message})
}

// playgroundInternalError logs the cause and keeps the JSON contract for the
// browser; the cause never reaches the page.
func (app *App) playgroundInternalError(writer http.ResponseWriter, err error) {
	app.logger.Error("playground request failed", "error", err)
	writePlaygroundError(writer, http.StatusInternalServerError, "internal_error", "Internal server error")
}

// playgroundCapture is the SSE tee between the shared chat controller and the
// playground page. It forwards every byte to the browser unchanged and parses
// the frames the controller writes so the assistant's final text can be
// persisted when the turn ends. The driver is the only writer and the
// controller returns only after the turn finished, so the accumulated state
// needs no locking.
type playgroundCapture struct {
	http.ResponseWriter
	pending bytes.Buffer
	text    strings.Builder
}

// Write forwards one frame and feeds the parser.
func (capture *playgroundCapture) Write(data []byte) (int, error) {
	capture.consume(data)
	return capture.ResponseWriter.Write(data)
}

// Flush keeps the streaming contract: the admin shell's pageWriter hides
// Flush but exposes the underlying writer through Unwrap, which
// http.ResponseController reaches.
func (capture *playgroundCapture) Flush() {
	_ = http.NewResponseController(capture.ResponseWriter).Flush()
}

// consume splits complete SSE frames out of the byte stream and applies them.
func (capture *playgroundCapture) consume(data []byte) {
	capture.pending.Write(data)
	for {
		raw := capture.pending.Bytes()
		index := bytes.Index(raw, []byte("\n\n"))
		if index < 0 {
			return
		}
		frame := string(raw[:index])
		capture.pending.Next(index + 2)
		capture.apply(frame)
	}
}

// apply records the parts of one frame the persisted transcript needs: text
// deltas accumulate, a tool call separates the text segments it interleaves,
// and done/error frames are terminal markers (kept for completeness even
// though only the text is persisted).
func (capture *playgroundCapture) apply(frame string) {
	var (
		event string
		data  string
	)
	for _, line := range strings.Split(frame, "\n") {
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		}
	}

	switch event {
	case "text":
		var payload struct {
			Content string `json:"content"`
		}
		if json.Unmarshal([]byte(data), &payload) == nil {
			capture.text.WriteString(payload.Content)
		}
	case "tool_call":
		// The tool exchange is not replayed (the persisted transcript is the
		// final text), but a separator keeps the interleaved text readable.
		capture.separate()
	case "done", "error":
		capture.separate()
	}
}

// separate terminates the current text segment with a blank line when a tool
// call or terminal frame follows it.
func (capture *playgroundCapture) separate() {
	current := capture.text.String()
	if current == "" {
		return
	}
	if last := current[len(current)-1]; last != '\n' && last != ' ' && last != '\t' {
		capture.text.WriteString("\n\n")
	}
}

// ensure the capture is a streaming writer.
var _ http.Flusher = (*playgroundCapture)(nil)
