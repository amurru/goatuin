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
	"path/filepath"
	"time"

	"github.com/amurru/goatuin/internal/client/aiclient"
	clientcontext "github.com/amurru/goatuin/internal/client/context"
	"github.com/amurru/goatuin/internal/client/conversation"
	"github.com/amurru/goatuin/internal/client/driver"
	"github.com/amurru/goatuin/internal/client/editpermissions"
	"github.com/amurru/goatuin/internal/client/filetracker"
	"github.com/amurru/goatuin/internal/client/fsm"
	"github.com/amurru/goatuin/internal/client/history"
	"github.com/amurru/goatuin/internal/client/permissions"
	"github.com/amurru/goatuin/internal/client/session"
	"github.com/amurru/goatuin/internal/client/settings"
	"github.com/amurru/goatuin/internal/client/skills"
	"github.com/amurru/goatuin/internal/client/snapshots"
	"github.com/amurru/goatuin/internal/client/tools"
	"github.com/amurru/goatuin/internal/client/tui"
	"github.com/amurru/goatuin/internal/client/vcs"
	"golang.org/x/term"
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
	plain := fs.Bool("plain", false, "line mode instead of the TUI")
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

	// Client capabilities: only the ones this build can honor, gated by the
	// settings and by whether Atuin's history database opened.
	capabilityEnabled := func(value *bool) bool { return value == nil || *value }
	capabilities := tools.CapabilityStrings(
		capabilityEnabled(loaded.AI.Capabilities.EnableHistorySearch) && historyDB != nil,
		capabilityEnabled(loaded.AI.Capabilities.EnableFileTools),
		capabilityEnabled(loaded.AI.Capabilities.EnableCommandExecution),
	)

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

	machine.Registry = tools.Registry{}

	// The model is read once at startup; /model can change it later.
	if loaded.AI.Model != nil {
		if trimmed := trimSpace(*loaded.AI.Model); trimmed != "" {
			machine.Ctx.Model = &trimmed
		}
	}

	// --- Tool executor and permission state ---
	fileTracker := &filetracker.Tracker{}
	editCache := &editpermissions.Cache{}
	if machine.Ctx.IsResumed {
		if raw, ok, err := manager.GetBranchMetadata(ctx, filetracker.MetadataKey); err == nil && ok {
			if restored, err := filetracker.FromJSON(raw); err == nil {
				fileTracker = restored
			}
		}
		if raw, ok, err := manager.GetBranchMetadata(ctx, editpermissions.MetadataKey); err == nil && ok {
			if restored, err := editpermissions.FromJSON(raw); err == nil {
				editCache = restored
			}
		}
	}

	var snapshotStore *snapshots.Store
	if store, err := snapshots.Open(filepath.Join(snapshotsDir(loaded.DataDir), manager.SessionID())); err == nil {
		snapshotStore = store
		// Bound the on-disk backups; the current session is never pruned.
		if removed, err := store.PruneSessions(snapshots.DefaultRetention); err != nil {
			fmt.Fprintf(logWriter, "atuin-ai: failed pruning snapshots: %v\n", err)
		} else {
			for _, dir := range removed {
				fmt.Fprintf(logWriter, "atuin-ai: pruned snapshots older than %s: %s\n", snapshots.DefaultRetention, dir)
			}
		}
	} else {
		fmt.Fprintf(logWriter, "atuin-ai: snapshots unavailable: %v\n", err)
	}

	globalPermissions, _ := permissions.GlobalPermissionsPath()
	projectRoot := cwd
	if vcsRootPtr != nil {
		projectRoot = *vcsRootPtr
	}
	resolver := permissions.NewResolver(cwd, globalPermissions)
	executor := &tools.Executor{
		FileTracker: fileTracker,
		Snapshot:    snapshotStore,
		History:     historyDB,
	}

	reader := bufio.NewReader(stdin)

	// --- Skills ---
	clientContext := clientcontext.Detect()
	skillRegistry := skills.Discover(projectRoot)
	skillSummaries, skillOverflow := skillRegistry.ServerSkills()
	wireSkills := make([]aiclient.SkillSummary, len(skillSummaries))
	for i, summary := range skillSummaries {
		wireSkills[i] = aiclient.SkillSummary{Name: summary.Name, Description: summary.Description}
	}
	skillCommands := make([]tui.SkillCommand, 0, len(skillRegistry.All()))
	for _, skill := range skillRegistry.All() {
		skillCommands = append(skillCommands, tui.SkillCommand{Name: skill.Name, Description: skill.Description})
	}

	// Running commands embedded in a skill needs the user's confirmation.
	// The TUI has no such dialog yet, so it declines instead of running them
	// silently; --plain asks on the terminal.
	makeSkillLoader := func(ask func(question string) (bool, error)) func(name string, arguments *string) (string, error) {
		return func(name string, arguments *string) (string, error) {
			shell := "sh"
			if clientContext.Shell != nil {
				shell = *clientContext.Shell
			}
			if skillRegistry.RunsCommands(name) {
				allowed, err := ask(fmt.Sprintf("Skill %q runs shell commands. Allow? [y/N]: ", name))
				if err != nil || !allowed {
					return "", fmt.Errorf("skill %q not loaded: running its commands was declined", name)
				}
			}
			argumentsValue := ""
			if arguments != nil {
				argumentsValue = *arguments
			}
			return skillRegistry.Load(ctx, name, argumentsValue, shell, executor.SkillRunner())
		}
	}

	api := &aiclient.Client{Endpoint: endpoint, Token: token}
	driveConfig := driver.Config{
		Endpoint:              endpoint,
		Token:                 token,
		SendCwd:               sendCwd,
		LastCommand:           lastCommand,
		ClientContext:         clientContext,
		AITomlPath:            loaded.ConfigPath,
		Yolo:                  loaded.AI.Yolo,
		Resolver:              resolver,
		EditPermissions:       editCache,
		ProjectRoot:           projectRoot,
		GlobalPermissionsFile: globalPermissions,
		Executor:              executor,
		Skills:                wireSkills,
		SkillsOverflow:        skillOverflow,
		SkillRunsCommands:     skillRegistry.RunsCommands,
	}

	resumeNotice := ""
	if machine.Ctx.IsResumed {
		if machine.Ctx.LastEventTime != nil {
			resumeNotice = fmt.Sprintf("  Continuing previous session (last active %s) - type /new to start a new session",
				machine.Ctx.LastEventTime.Local().Format("2006-01-02 15:04"))
		} else {
			resumeNotice = "  Continuing previous session - type /new to start a new session"
		}
	}

	// The TUI needs a terminal for both directions. The shell widget can hand
	// us a redirected stdin (a file or /dev/null) while the keyboard is still
	// on the controlling terminal, so fall back to /dev/tty; without one,
	// keep the line mode.
	tuiInput := stdin
	runTUI := !*plain && isTerminal(stdout)
	if runTUI && !isTerminalInput(stdin) {
		if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
			defer tty.Close()
			tuiInput = tty
		} else {
			runTUI = false
		}
	}

	if runTUI {
		// The tool permission prompt is the confirmation for a skill that
		// embeds commands (its LoadSkill prompt says so), as upstream.
		executor.Skills = makeSkillLoader(func(string) (bool, error) { return true, nil })
		var tipRotation *tui.TipRotation
		if capabilityEnabled(loaded.AI.Tips) {
			tipRotation = tui.NewTipRotation()
		}
		model := tui.New(tui.Options{
			InitialPrompt: fs.Arg(0),
			ResumeNotice:  resumeNotice,
			Skills:        skillCommands,
			Tips:          tipRotation,
			ProjectScope:  permissions.DetectProjectScope(vcsRootPtr, loaded.Home, cwd),
			TipContext: tui.TipContext{
				ModelSet:         machine.Ctx.Model != nil,
				SendCwd:          sendCwd,
				SendLastCommand:  loaded.AI.Opening.SendLastCommand != nil && *loaded.AI.Opening.SendLastCommand,
				CommandExecution: capabilityEnabled(loaded.AI.Capabilities.EnableCommandExecution),
			},
		})
		app := driver.New(machine, api, manager, driveConfig, model)
		model.Attach(app)
		app.Log = logWriter
		app.Start(ctx)
		defer app.Close()

		if err := tui.Run(model, tui.ProgramOptions{Input: tuiInput, Output: stdout}); err != nil {
			fmt.Fprintf(stderr, "atuin-ai: failed running AI TUI: %v\n", err)
			return 1
		}
		emitShellResult(*hook, app.ExitAction(), app.ExitCommand(), stdout, stderr)
		return 0
	}

	// --- Line mode ---
	plainUI := newPlainUI(reader, stdout, *hook)
	// As in the TUI, the tool permission prompt already confirmed a skill
	// that embeds commands.
	executor.Skills = makeSkillLoader(func(string) (bool, error) { return true, nil })

	app := driver.New(machine, api, manager, driveConfig, plainUI)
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
		line, ok := plainUI.readLine()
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

// isTerminal reports whether w is a terminal, for choosing the TUI.
func isTerminal(w io.Writer) bool {
	file, ok := w.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// isTerminalInput reports whether r is a terminal usable as TUI input.
func isTerminalInput(r io.Reader) bool {
	file, ok := r.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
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

// snapshotsDir is where AI backups live: the data directory's ai/snapshots,
// or the legacy location when the new one does not exist yet and ATUIN_HOME
// is unset.
func snapshotsDir(dataDir string) string {
	path := filepath.Join(dataDir, "ai", "snapshots")
	if _, err := os.Stat(path); os.IsNotExist(err) && os.Getenv("ATUIN_HOME") == "" {
		if dirs, err := settings.FromEnv(); err == nil {
			if legacy, err := dirs.LegacyDataDir(); err == nil {
				legacyPath := filepath.Join(legacy, "ai", "snapshots")
				if _, err := os.Stat(legacyPath); err == nil {
					return legacyPath
				}
			}
		}
	}
	return path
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
