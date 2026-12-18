// Package context builds the machine identity the client sends with every
// chat request: OS, shell, and Linux distribution. It ports upstream
// client/src/context.rs and distro.rs.
package context

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Client is the machine identity, computed once per session.
type Client struct {
	OS     string
	Shell  *string
	Distro *string
}

// Detect reads the current process environment.
func Detect() Client {
	osName := detectOS()
	shell := detectShell()
	client := Client{OS: osName, Shell: &shell}
	if osName == "linux" {
		distro := DetectLinuxDistribution()
		client.Distro = &distro
	}
	return client
}

// Payload is the JSON "context" field of a chat request. Field order matches
// upstream's serde_json::json! construction: os, shell, pwd, last_command,
// distro. Shell and Pwd are always present (null when unset); the last two are
// omitted when absent.
type Payload struct {
	OS          string  `json:"os"`
	Shell       *string `json:"shell"`
	Pwd         *string `json:"pwd"`
	LastCommand *string `json:"last_command,omitempty"`
	Distro      *string `json:"distro,omitempty"`
}

// JSON serializes the identity for one request. pwd is computed fresh when
// sendCwd is true. lastCommand is the already-formatted history entry.
func (c Client) JSON(sendCwd bool, lastCommand *string) Payload {
	payload := Payload{OS: c.OS, Shell: c.Shell, LastCommand: lastCommand}
	if sendCwd {
		if dir, err := os.Getwd(); err == nil {
			payload.Pwd = &dir
		}
	}
	payload.Distro = c.Distro
	return payload
}

// detectShell: $ATUIN_SHELL (which the widgets set), else the name of
// $SHELL, else "unknown".
func detectShell() string {
	fromEnv := func(name string) (string, bool) {
		value, ok := os.LookupEnv(name)
		if !ok || strings.TrimSpace(value) == "" {
			return "", false
		}
		base := filepath.Base(strings.TrimSpace(value))
		base = strings.TrimLeft(base, "-")
		base = strings.ToLower(base)
		return base, base != ""
	}
	if shell, ok := fromEnv("ATUIN_SHELL"); ok {
		return shell
	}
	if shell, ok := fromEnv("SHELL"); ok {
		return shell
	}
	return "unknown"
}

// detectOS maps Go's runtime.GOOS to upstream's env::consts::OS spelling.
func detectOS() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	case "linux":
		return "linux"
	case "windows":
		return "windows"
	default:
		return "Other: " + runtime.GOOS
	}
}

// DetectLinuxDistribution reads the release files in upstream's order.
//
// Divergence: upstream falls back to running `lsb_release -a`; this port does
// not execute processes for context detection, so an unrecognized system
// reports "Unknown" instead. Every mainstream distribution is identified by
// /etc/os-release or a release file before that fallback.
func DetectLinuxDistribution() string {
	if content, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(content), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				_, value, _ := strings.Cut(line, "=")
				return strings.Trim(value, `"`)
			}
		}
	}
	if version, err := os.ReadFile("/etc/debian_version"); err == nil {
		return "Debian " + strings.TrimSpace(string(version))
	}
	for _, release := range []string{"/etc/centos-release", "/etc/redhat-release", "/etc/fedora-release"} {
		if content, err := os.ReadFile(release); err == nil {
			return strings.TrimSpace(string(content))
		}
	}
	if content, err := os.ReadFile("/etc/arch-release"); err == nil && strings.TrimSpace(string(content)) != "" {
		return "Arch Linux"
	}
	if version, err := os.ReadFile("/etc/alpine-release"); err == nil {
		return "Alpine " + strings.TrimSpace(string(version))
	}
	if content, err := os.ReadFile("/etc/SuSE-release"); err == nil {
		first, _, _ := strings.Cut(string(content), "\n")
		return strings.TrimSpace(first)
	}
	return "Unknown"
}
