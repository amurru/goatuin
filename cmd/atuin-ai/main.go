// Command atuin-ai is the Go port of the Atuin AI shell agent: the client
// half of goatuin. It binds `?` at an empty shell prompt, chats with an
// Atuin AI server (goatuin or any compatible one), and runs the client-side
// tools the server asks for.
//
// Like cmd/goatuin, this entry point is a thin shim: it parses the CLI and
// hands control to internal/client/cli. The agent loop, session store, and
// TUI live in internal/client.
package main

import (
	"os"

	"github.com/amurru/goatuin/internal/client/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
