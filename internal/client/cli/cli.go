// Package cli parses the atuin-ai command line and wires the subcommands.
//
// The surface mirrors the upstream standalone client (clap):
//
//	atuin-ai init <zsh|bash|fish>
//	atuin-ai inline [--verbose] [--api-endpoint URL] [--api-token TOKEN]
//	                [--hook] [PROMPT]
//
// `init` prints the shell integration that binds `?` at an empty prompt.
// `inline` starts the agent; in this milestone it validates its arguments and
// settings but the agent loop is not wired yet.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"

	"github.com/amurru/goatuin/internal/client/logging"
	"github.com/amurru/goatuin/internal/client/settings"
	"github.com/amurru/goatuin/internal/client/shellinit"
)

// version is the client build identity. Release builds set it with
// -ldflags "-X github.com/amurru/goatuin/internal/client/cli.version=<tag>";
// development builds report "devel".
var version = "devel"

// loadSettings is the settings seam tests replace.
var loadSettings = settings.Load

// Run parses args and returns the process exit code. It is split from main so
// the CLI contract is testable without spawning a process.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}

	switch args[0] {
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "inline":
		return runInline(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	case "-V", "--version", "version":
		fmt.Fprintf(stdout, "atuin-ai %s\n", version)
		return 0
	default:
		fmt.Fprintf(stderr, "atuin-ai: unrecognized subcommand %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: atuin-ai <COMMAND>")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  init    Print the shell integration that binds `?` at an empty prompt")
	fmt.Fprintln(w, "          (zsh, bash or fish)")
	fmt.Fprintln(w, "  inline  Chat with the agent in a small TUI below the prompt")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Options:")
	fmt.Fprintln(w, "  -h, --help     Print help")
	fmt.Fprintln(w, "  -V, --version  Print version")
}

func runInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: atuin-ai init <zsh|bash|fish>")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Evaluate the output after `atuin init`, e.g. in ~/.zshrc:")
		fmt.Fprintln(stderr, "  eval \"$(atuin init zsh)\"")
		fmt.Fprintln(stderr, "  eval \"$(atuin-ai init zsh)\"")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	script, ok := shellinit.Script(fs.Arg(0))
	if !ok {
		fmt.Fprintf(stderr, "atuin-ai init: unsupported shell %q (want zsh, bash, or fish)\n", fs.Arg(0))
		return 2
	}
	io.WriteString(stdout, script)
	return 0
}

func runInline(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("inline", flag.ContinueOnError)
	fs.SetOutput(stderr)

	verbose := fs.Bool("verbose", false, "enable verbose logging")
	apiEndpoint := fs.String("api-endpoint", "", "custom API endpoint; defaults to `endpoint` in ai.toml")
	apiToken := fs.String("api-token", "", "custom API token; defaults to `api_token` in ai.toml")
	hook := fs.Bool("hook", false, "answer the shell widget on stderr")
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
	_ = hook
	_ = apiToken
	_ = fs.Arg(0)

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

	closeLog := initLogging(*verbose, stderr)
	defer closeLog()

	fmt.Fprintln(stderr, "atuin-ai: the agent loop is not implemented yet in this milestone")
	return 1
}

// initLogging opens the rotating log file. A failure to open it disables file
// logging rather than failing the command, as upstream logs a warning and
// continues. The returned function closes the writer.
func initLogging(verbose bool, stderr io.Writer) func() {
	dirs, err := settings.FromEnv()
	if err != nil {
		return func() {}
	}
	logsDir, err := dirs.LogsDir()
	if err != nil {
		return func() {}
	}
	writer, err := logging.NewWriter(logsDir)
	if err != nil {
		return func() {}
	}
	var mirror io.Writer
	if verbose {
		mirror = stderr
	}
	logger := logging.New(writer, mirror, logging.ParseLevel(os.Getenv("ATUIN_LOG")))
	logger.Debug("atuin-ai starting", "version", version)
	return func() { _ = writer.Close() }
}
