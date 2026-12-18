package buildtest

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestExecutionConfinement is the real-tree gate. `make check-exec` runs this
// test directly, and plain `go test ./...` runs it along with every other
// package (blueprint 3.14/D29).
func TestExecutionConfinement(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))

	if err := Check(root); err != nil {
		t.Fatalf("execution-confinement check failed (3.14/D29):\n%v", err)
	}
}

// TestExecutionConfinementRejectsStagedFixture proves the check has teeth: the
// fixture lives under testdata so the Go toolchain never builds it, and the
// scanner must reject each of the three forbidden forms.
func TestExecutionConfinementRejectsStagedFixture(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	fixture := filepath.Join(wd, "testdata", "violating")

	violations, err := Scan(fixture)
	if err != nil {
		t.Fatalf("Scan(%s): %v", fixture, err)
	}

	wantTargets := []string{
		"os/exec",
		"syscall.Exec",
		"syscall.ForkExec",
		"syscall.StartProcess",
		"os.StartProcess",
		"os/exec.Command",
		"os/exec.CommandContext",
	}
	found := make(map[string]bool, len(violations))
	for _, violation := range violations {
		found[violation.Target] = true
		if !strings.Contains(violation.Package, "internal/buildtest/testdata/violating") {
			t.Errorf("violation package = %q, want it to name the staged fixture", violation.Package)
		}
	}
	for _, target := range wantTargets {
		if !found[target] {
			t.Errorf("Scan(%s) did not report %s; violations = %+v", fixture, target, violations)
		}
	}

	err = Check(fixture)
	if err == nil {
		t.Fatal("Check(fixture) = nil, want a failure for the staged violating package")
	}
	message := err.Error()
	t.Logf("staged fixture correctly rejected:\n%s", message)
	for _, substring := range []string{
		"package ",
		"internal/buildtest/testdata/violating",
		"imports os/exec",
		"uses syscall.Exec",
		"uses syscall.ForkExec",
		"uses syscall.StartProcess",
		"uses os.StartProcess",
		"internal/config",
		"3.14/D29",
		"docs/BLUEPRINT.md",
	} {
		if !strings.Contains(message, substring) {
			t.Errorf("Check(fixture) error = %q, want it to contain %q", message, substring)
		}
	}
}

// TestExecutionConfinementWidenedFixtures pins each P1-14 negative fixture and
// its expected target set, including the benign Getpid fixture that must stay
// silent.
func TestExecutionConfinementWidenedFixtures(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	tests := []struct {
		name    string
		targets []string
	}{
		{name: "forkexec", targets: []string{"syscall.ForkExec"}},
		{name: "startprocess", targets: []string{"syscall.StartProcess"}},
		{name: "dotimport-syscall", targets: []string{"syscall.ForkExec", "syscall.StartProcess"}},
		{name: "dotimport-exec", targets: []string{"os/exec", "os/exec.Command", "os/exec.CommandContext"}},
		{name: "aliased-exec", targets: []string{"os/exec", "os/exec.Command", "os/exec.CommandContext"}},
		{name: "funcvalue", targets: []string{"os.StartProcess", "syscall.ForkExec"}},
		{name: "benign-syscall", targets: nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := filepath.Join(wd, "testdata", "violating", test.name)
			violations, err := Scan(fixture)
			if err != nil {
				t.Fatalf("Scan(%s): %v", fixture, err)
			}

			found := make(map[string]bool, len(violations))
			for _, violation := range violations {
				found[violation.Target] = true
				if !strings.Contains(violation.Package, "internal/buildtest/testdata/violating/"+test.name) {
					t.Errorf("violation package = %q, want it to name fixture %q", violation.Package, test.name)
				}
			}
			if len(found) != len(test.targets) {
				t.Errorf("Scan(%s) targets = %v, want exactly %v", fixture, sortedKeys(found), test.targets)
			}
			for _, target := range test.targets {
				if !found[target] {
					t.Errorf("Scan(%s) did not report %s; violations = %+v", fixture, target, violations)
				}
			}
		})
	}
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// TestExecutionConfinementAllowsInternalConfig proves the server's allowlisted
// package is exempt, including when it imports os/exec.
func TestExecutionConfinementAllowsInternalConfig(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/staged\n\ngo 1.25\n")
	writeTestFile(t, filepath.Join(root, "internal", "config", "secrets.go"),
		"package config\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")

	if err := Check(root); err != nil {
		t.Fatalf("Check() reported the allowlisted package: %v", err)
	}
}

// TestExecutionConfinementAllowsClientTools proves the client's tool executor
// is the second allowlisted package, and that no other client package is.
func TestExecutionConfinementAllowsClientTools(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/staged\n\ngo 1.25\n")
	writeTestFile(t, filepath.Join(root, "internal", "client", "tools", "shell.go"),
		"package tools\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	if err := Check(root); err != nil {
		t.Fatalf("Check() reported the allowlisted client package: %v", err)
	}

	writeTestFile(t, filepath.Join(root, "internal", "client", "fsm", "fsm.go"),
		"package fsm\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	if err := Check(root); err == nil {
		t.Fatal("Check() accepted os/exec outside the allowlist")
	}
}

func TestScanSourceRejectsForbiddenForms(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		targets []string
	}{
		{
			name:    "os/exec import",
			source:  "package staged\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n",
			targets: []string{"os/exec"},
		},
		{
			name:    "os/exec aliased import",
			source:  "package staged\n\nimport run \"os/exec\"\n\nvar _ = run.Command\n",
			targets: []string{"os/exec"},
		},
		{
			name:    "syscall.Exec selector",
			source:  "package staged\n\nimport \"syscall\"\n\nfunc f() { _ = syscall.Exec }\n",
			targets: []string{"syscall.Exec"},
		},
		{
			name:    "syscall.Exec aliased selector",
			source:  "package staged\n\nimport sys \"syscall\"\n\nfunc f() { _ = sys.Exec }\n",
			targets: []string{"syscall.Exec"},
		},
		{
			name:    "syscall.Exec dot import",
			source:  "package staged\n\nimport . \"syscall\"\n\nfunc f() { _ = Exec(\"x\", nil, nil) }\n",
			targets: []string{"syscall.Exec"},
		},
		{
			name:    "os.StartProcess selector",
			source:  "package staged\n\nimport \"os\"\n\nfunc f() { _, _ = os.StartProcess(\"x\", nil, nil) }\n",
			targets: []string{"os.StartProcess"},
		},
		{
			name:    "os.StartProcess aliased selector",
			source:  "package staged\n\nimport o \"os\"\n\nfunc f() { _, _ = o.StartProcess(\"x\", nil, nil) }\n",
			targets: []string{"os.StartProcess"},
		},
		{
			name:    "os.StartProcess dot import",
			source:  "package staged\n\nimport . \"os\"\n\nfunc f() { _, _ = StartProcess(\"x\", nil, nil) }\n",
			targets: []string{"os.StartProcess"},
		},
		{
			name:    "syscall.ForkExec selector",
			source:  "package staged\n\nimport \"syscall\"\n\nfunc f() { _, _ = syscall.ForkExec(\"x\", nil, nil) }\n",
			targets: []string{"syscall.ForkExec"},
		},
		{
			name:    "syscall.StartProcess selector",
			source:  "package staged\n\nimport \"syscall\"\n\nfunc f() { _, _ = syscall.StartProcess(\"x\", nil, nil) }\n",
			targets: []string{"syscall.StartProcess"},
		},
		{
			name:    "syscall.ForkExec function value",
			source:  "package staged\n\nimport \"syscall\"\n\nvar f = syscall.ForkExec\n\nvar _ = f\n",
			targets: []string{"syscall.ForkExec"},
		},
		{
			name:    "os.StartProcess function value",
			source:  "package staged\n\nimport \"os\"\n\nfunc g() { f := os.StartProcess; _ = f }\n",
			targets: []string{"os.StartProcess"},
		},
		{
			name:    "os/exec aliased Command",
			source:  "package staged\n\nimport e \"os/exec\"\n\nfunc f() { _ = e.Command(\"true\") }\n",
			targets: []string{"os/exec", "os/exec.Command"},
		},
		{
			name:    "os/exec aliased CommandContext",
			source:  "package staged\n\nimport run \"os/exec\"\n\nfunc f() { _ = run.CommandContext(nil, \"true\") }\n",
			targets: []string{"os/exec", "os/exec.CommandContext"},
		},
		{
			name:    "syscall dot import ForkExec and StartProcess",
			source:  "package staged\n\nimport . \"syscall\"\n\nfunc f() { _, _ = ForkExec(\"x\", nil, nil); _, _ = StartProcess(\"x\", nil, nil) }\n",
			targets: []string{"syscall.ForkExec", "syscall.StartProcess"},
		},
		{
			name:    "syscall dot import function value",
			source:  "package staged\n\nimport . \"syscall\"\n\nvar f = ForkExec\n\nvar _ = f\n",
			targets: []string{"syscall.ForkExec"},
		},
		{
			name:    "os/exec dot import Command and CommandContext",
			source:  "package staged\n\nimport . \"os/exec\"\n\nfunc f() { _ = Command(\"true\"); _ = CommandContext(nil, \"true\") }\n",
			targets: []string{"os/exec", "os/exec.Command", "os/exec.CommandContext"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			violations, err := scanSource("staged", "staged.go", []byte(test.source))
			if err != nil {
				t.Fatalf("scanSource() error = %v", err)
			}
			found := make(map[string]bool, len(violations))
			for _, violation := range violations {
				found[violation.Target] = true
			}
			for _, target := range test.targets {
				if !found[target] {
					t.Errorf("scanSource() did not report %s; violations = %+v", target, violations)
				}
			}
		})
	}
}

func TestScanSourceAllowsSafeBusiness(t *testing.T) {
	sources := []string{
		"package staged\n\nimport \"syscall\"\n\nvar _ = syscall.Getpid\n",
		"package staged\n\nimport \"os\"\n\nvar _ = os.Getpid\n",
		"package staged\n\nfunc Exec() {}\n\nfunc f() { Exec() }\n",
		"package staged\n\nvar StartProcess = func() {}\n\nfunc f() { StartProcess() }\n",
		"package staged\n\nimport . \"syscall\"\n\nfunc f() int { return Getpid() }\n",
		"package staged\n\nfunc ForkExec() {}\n\nfunc f() { ForkExec() }\n",
		"package staged\n\nvar ForkExec = func() {}\n\nfunc f() { ForkExec() }\n",
	}
	for _, source := range sources {
		violations, err := scanSource("staged", "staged.go", []byte(source))
		if err != nil {
			t.Fatalf("scanSource() error = %v", err)
		}
		if len(violations) != 0 {
			t.Errorf("scanSource() = %+v, want no violations for safe source %q", violations, source)
		}
	}
}

func writeTestFile(t *testing.T, filename, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(filename), err)
	}
	if err := os.WriteFile(filename, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", filename, err)
	}
}
