package buildtest

// P4-01/P4-02 invariants that no other test would catch: the image must stay
// scratch, non-root, shell-free by construction, and correctly wired, and the
// compose file must keep the mounts and healthcheck the docs promise.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readRepoFile reads one file from the repository root.
func readRepoFile(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// TestDockerfileInvariants pins the P4-01 acceptance shape: a static
// CGO-free build, a scratch final stage, numeric non-root user, the
// healthcheck helper, the config entrypoint, and the license files.
func TestDockerfileInvariants(t *testing.T) {
	root := repoRoot(t)
	dockerfile := readRepoFile(t, root, "Dockerfile")

	for _, want := range []string{
		"CGO_ENABLED=0",
		"FROM scratch",
		"USER 65532:65532",
		`EXPOSE 8080`,
		`VOLUME ["/data"]`,
		`HEALTHCHECK`,
		`CMD ["/healthcheck"]`,
		`ENTRYPOINT ["/goatuin", "-config", "/etc/goatuin/config.toml"]`,
		"COPY LICENSE NOTICE",
		"go build -trimpath -ldflags=\"-s -w -X main.version=${VERSION} -X main.revision=${REVISION}\" -o /out/goatuin ./cmd/goatuin",
		"go build -trimpath -ldflags=\"-s -w\" -o /out/healthcheck ./cmd/healthcheck",
	} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("Dockerfile does not contain %q (P4-01 invariant)", want)
		}
	}
	// A shell in the final stage would break the scratch contract.
	if index := strings.Index(dockerfile, "FROM scratch"); index >= 0 {
		finalStage := dockerfile[index:]
		for _, banned := range []string{"RUN ", "SHELL "} {
			if strings.Contains(finalStage, banned) {
				t.Errorf("final scratch stage contains %q; it must carry only binaries and data", banned)
			}
		}
	}
}

// TestComposeInvariants pins the P4-02 wiring: read-only config mount, data
// volume, healthcheck, loopback-only port publish, and host-gateway mapping.
func TestComposeInvariants(t *testing.T) {
	root := repoRoot(t)
	compose := readRepoFile(t, root, "docker-compose.yml")

	for _, want := range []string{
		"./config.toml:/etc/goatuin/config.toml:ro",
		"goatuin-data:/data",
		`test: ["CMD", "/healthcheck"]`,
		`"127.0.0.1:8080:8080"`,
		"host.docker.internal:host-gateway",
		"name: goatuin-data",
	} {
		if !strings.Contains(compose, want) {
			t.Errorf("docker-compose.yml does not contain %q (P4-02 invariant)", want)
		}
	}
}

// TestGHCRComposeInvariants pins the deploy-from-GHCR compose file: it pulls
// the published image (pinnable by version) and keeps the same mounts,
// healthcheck, and loopback binding as the build-based file.
func TestGHCRComposeInvariants(t *testing.T) {
	root := repoRoot(t)
	compose := readRepoFile(t, root, "docker-compose.ghcr.yml")

	for _, want := range []string{
		"image: ghcr.io/amurru/goatuin:${GOATUIN_VERSION:-latest}",
		"./config.toml:/etc/goatuin/config.toml:ro",
		"goatuin-data:/data",
		`test: ["CMD", "/healthcheck"]`,
		`"127.0.0.1:8080:8080"`,
		"host.docker.internal:host-gateway",
	} {
		if !strings.Contains(compose, want) {
			t.Errorf("docker-compose.ghcr.yml does not contain %q", want)
		}
	}
	if strings.Contains(compose, "build:") {
		t.Error("docker-compose.ghcr.yml must not build; it deploys the published image")
	}
}
