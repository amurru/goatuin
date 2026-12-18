package context

import (
	"encoding/json"
	"testing"
)

func TestDetectShell(t *testing.T) {
	cases := map[string]struct {
		atuinShell string
		shell      string
		want       string
	}{
		"ATUIN_SHELL wins": {"/usr/bin/zsh", "/bin/bash", "zsh"},
		"SHELL fallback":   {"", "/usr/bin/fish", "fish"},
		"login shell dash": {"", "-/bin/zsh", "zsh"},
		"bare name":        {"bash", "", "bash"},
		"unknown":          {"", "", "unknown"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ATUIN_SHELL", tc.atuinShell)
			t.Setenv("SHELL", tc.shell)
			if got := detectShell(); got != tc.want {
				t.Fatalf("detectShell() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPayloadJSON(t *testing.T) {
	shell := "zsh"
	distro := "Arch Linux"
	last := "History ID: 1 - `ls`\n[2026-01-01 00:00:00] (in `/repo`, exit 0)"
	client := Client{OS: "linux", Shell: &shell, Distro: &distro}

	payload := client.JSON(false, &last)
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"os":"linux","shell":"zsh","pwd":null,"last_command":"History ID: 1 - ` + "`" + `ls` + "`" + `\n[2026-01-01 00:00:00] (in ` + "`" + `/repo` + "`" + `, exit 0)","distro":"Arch Linux"}`
	if string(encoded) != want {
		t.Fatalf("got  %s\nwant %s", encoded, want)
	}
}

func TestDetectOS(t *testing.T) {
	if got := detectOS(); got == "" {
		t.Fatal("detectOS returned an empty name")
	}
}

func TestDetectLinuxDistribution(t *testing.T) {
	if got := DetectLinuxDistribution(); got == "" {
		t.Fatal("DetectLinuxDistribution returned an empty name")
	}
}
