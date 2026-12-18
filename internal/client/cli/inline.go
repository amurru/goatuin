package cli

// The inline agent session: settings, history, session resume, and the driver
// loop. Ports upstream client/src/commands/inline.rs.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"github.com/amurru/goatuin/internal/client/aiclient"
	clientcontext "github.com/amurru/goatuin/internal/client/context"
	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/driver"
	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/client/history"
	"github.com/amurru/goatuin/internal/client/session"
	"github.com/amurru/goatuin/internal/client/settings"
	"github.com/amurru/goatuin/internal/client/vcs"
)

// DBTimeout is how long to wait on a locked SQLite database, matching Atuin's
// default local timeout.
const DBTimeout = 2 * time.Second

func runInline(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("inline", flag.ContinueOnError)
	fs.SetOutput(stderr)

	verbose := fs.Bool("verbose", false, "enable verbose logging")
	apiEndpoint := fs.String("api-endpoint", "", "custom API endpoint; defaults to `endpoint` in ai.toml")
	apiToken := fs.String("api-token", "", "custom API token; defaults to `api_token` in ai.toml")
	hook := fs.Bool("hook", false, "answer the shell widget on stderr")
	plain := fs.Bool("plain", true, "line mode instead of the TUI (the TUI lands in C3)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: atuin-ai inline [OPTIONS] [PROMPT]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Options:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	_ = plain

	loaded, err := loadSettings()
	if err != nil {
		fmt.Fprintf(stderr, "atuin-ai: %v\n", err)
		return 1
	}

	endpoint := loaded.AI.Endpoint
	if *apiEndpoint != "" {
		parsed, err := url.Parse(*apiEndpoint)
		if err != nil || !parsed.IsAbs() || parsed.Host == "" {
			fmt.Fprintf(stderr, "atuin-ai: invalid --api-endpoint URL %q\n", *apiEndpoint)
			return 2
		}
		endpoint = parsed
	}
	if endpoint == nil {
		fmt.Fprintf(stderr, "atuin-ai: %v\n", settings.NoEndpointError(loaded.ConfigPath, loaded.Home))
		return 1
	}
	token := *apiToken
	if token == "" {
		token = loaded.AI.APIToken
	}

	_, logWriter, closeLog := initLogging(*verbose, stderr)
	defer closeLog()

	ctx := context.Background()

	// Atuin's history: optional. Without it the chat still works, minus the
	// history tool and the last-command context.
	var historyDB *history.DB
	if db, err := history.Open(ctx, loaded.HistoryDBPath, DBTimeout); err == nil {
		historyDB = db
		defer db.Close()
	}

	var lastCommand *string
	if historyDB != nil && loaded.AI.Opening.SendLastCommand != nil && *loaded.AI.Opening.SendLastCommand {
		if last, err := historyDB.Last(ctx); err == nil && last != nil {
			formatted := history.FormatLastCommand(*last, history.LocalOffset())
			lastCommand = &formatted
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	var cwdPtr *string
	if cwd != "" {
		cwdPtr = &cwd
	}
	vcsRoot, hasVCSRoot := vcs.Root(cwd)
	var vcsRootPtr *string
	if hasVCSRoot {
		vcsRootPtr = &vcsRoot
	}

	sendCwd := (loaded.AI.Opening.SendCwd != nil && *loaded.AI.Opening.SendCwd) ||
		(loaded.AI.SendCwd != nil && *loaded.AI.SendCwd)

	// --- Session: resume or create ---
	store, err := session.Open(ctx, loaded.AI.DBPath, DBTimeout)
	if err != nil {
		fmt.Fprintf(stderr, "atuin-ai: failed to open AI session database: %v\n", err)
		return 1
	}
	defer store.Close()
	service := session.NewLocalService(store)

	window, hasWindow := loaded.ResumeWindow()
	var windowPtr *time.Duration
	if hasWindow {
		windowPtr = &window
	}
	stored, err := service.FindResumable(ctx, cwdPtr, vcsRootPtr, windowPtr)
	if err != nil {
		fmt.Fprintf(stderr, "atuin-ai: failed to look up a resumable session: %v\n", err)
		return 1
	}

	// Client capabilities: only the ones this build can honor. Tool
	// capabilities join in C2.
	capabilities := []string{"client_invocations"}

	var manager *session.Manager
	var machine *fsm.AgentFsm
	if stored != nil {
		resumed, events, serverSessionID, lastEventUnix, invocationID, err := session.Resume(ctx, service, stored)
		if err != nil {
			fmt.Fprintf(stderr, "atuin-ai: failed to resume the session: %v\n", err)
			return 1
		}
		manager = resumed
		hasAPIContent := false
		for _, event := range events {
			if event.APIContent() {
				hasAPIContent = true
				break
			}
		}
		if hasAPIContent {
			events = append(events, conversation.SystemContext{
				Content: "[Note: The user has started a new invocation of Atuin AI. Prior messages from this session are from an earlier invocation.]",
			})
			viewStart := len(events)
			var lastTime *time.Time
			if lastEventUnix != nil {
				converted := time.Unix(*lastEventUnix, 0).UTC()
				lastTime = &converted
			}
			machine = fsm.FromSession(events, serverSessionID, capabilities, invocationID, viewStart, true, lastTime)
		} else {
			machine = fsm.New(capabilities, invocationID)
		}
	} else {
		manager = session.NewManager(service, cwdPtr, vcsRootPtr)
		machine = fsm.New(capabilities, manager.InvocationID())
	}

	// The model is read once at startup; /model can change it later.
	if loaded.AI.Model != nil {
		if trimmed := trimSpace(*loaded.AI.Model); trimmed != "" {
			machine.Ctx.Model = &trimmed
		}
	}

	reader := bufio.NewReader(stdin)
	ui := newPlainUI(reader, stdout, *hook)

	api := &aiclient.Client{Endpoint: endpoint, Token: token}
	app := driver.New(machine, api, manager, driver.Config{
		Endpoint:      endpoint,
		Token:         token,
		SendCwd:       sendCwd,
		LastCommand:   lastCommand,
		ClientContext: clientcontext.Detect(),
		AITomlPath:    loaded.ConfigPath,
		Yolo:          loaded.AI.Yolo,
	}, ui)
	app.Log = logWriter
	app.Start(ctx)
	defer app.Close()

	// The initial prompt is submitted immediately, as the TUI does.
	if prompt := fs.Arg(0); prompt != "" {
		app.Send(fsm.UserSubmit{Message: prompt})
		if app.Pump() {
			emitShellResult(*hook, app.ExitAction(), app.ExitCommand(), stdout, stderr)
			return 0
		}
	}

	for {
		fmt.Fprint(stdout, "> ")
		line, ok := ui.readLine()
		if !ok {
			break
		}
		trimmed := trimSpace(line)
		if trimmed == "" {
			continue
		}
		if trimmed == "exit" || trimmed == "quit" {
			break
		}
		app.Send(fsm.UserSubmit{Message: line})
		if app.Pump() {
			break
		}
	}

	emitShellResult(*hook, app.ExitAction(), app.ExitCommand(), stdout, stderr)
	return 0
}

// emitShellResult prints the widget protocol line. In hook mode the widget has
// swapped stderr into the capture pipe, so markers go to stderr; otherwise the
// command goes to stdout.
func emitShellResult(hook bool, action fsm.ExitAction, command string, stdout, stderr io.Writer) {
	if hook {
		switch action {
		case fsm.ExitExecute:
			fmt.Fprintf(stderr, "__atuin_ai_execute__:%s\n", command)
		case fsm.ExitInsert:
			fmt.Fprintf(stderr, "__atuin_ai_insert__:%s\n", command)
		default:
			fmt.Fprintln(stderr, "__atuin_ai_cancel__")
		}
		return
	}
	switch action {
	case fsm.ExitExecute, fsm.ExitInsert:
		fmt.Fprintln(stdout, command)
	}
}

func trimSpace(value string) string {
	start, end := 0, len(value)
	for start < end && isSpace(value[start]) {
		start++
	}
	for end > start && isSpace(value[end-1]) {
		end--
	}
	return value[start:end]
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}
