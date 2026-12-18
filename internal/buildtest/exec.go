// Package buildtest holds repository-level invariant checks that run as
// ordinary Go tests, so `go test ./...` enforces them as well as the
// corresponding `make` targets.
package buildtest

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// AllowedExecPackage is the single package permitted to execute a process:
// the operator-configured `{ cmd = ... }` secret fetch lives in
// internal/config/secrets.go (blueprint 3.14/D29).
const AllowedExecPackage = "internal/config"

// AllowedClientExecPackage is the client's tool executor: running shell
// commands is a product feature there, gated by the permission resolver
// (docs/CLIENT-PORT-PLAN.md D6).
const AllowedClientExecPackage = "internal/client/tools"

// AllowedTestExecPackage is the test-only pty harness. The directory has no
// production files, so it ships nothing; starting a binary under a pty is the
// only way to test the real terminal path (ADR 0020's amendment).
const AllowedTestExecPackage = "internal/client/tuitest"

// Violation describes one breach of the execution-confinement rule.
type Violation struct {
	// Package is the module-relative package path that contains the breach.
	Package string
	// Verb is "imports" for an import path or "uses" for a selector.
	Verb string
	// Target names the confined form, e.g. "os/exec", "syscall.Exec",
	// "syscall.ForkExec", "syscall.StartProcess", "os.StartProcess", or a
	// qualified os/exec call such as "e.Command".
	Target string
	// File is the module-relative file path.
	File string
	// Line is the 1-based source line.
	Line int
}

// Error renders the failure in the wording required by blueprint 3.14/D29:
// it names the offending package and cites the rule.
func (v Violation) Error() string {
	return fmt.Sprintf(
		"package %s %s %s; process execution is confined to %s, %s per 3.14/D29 - see docs/BLUEPRINT.md (at %s:%d)",
		v.Package, v.Verb, v.Target, AllowedExecPackage, AllowedClientExecPackage, v.File, v.Line,
	)
}

// Check enforces D29/guardrail 3.14 over the tree rooted at start: no package
// outside internal/config may import os/exec or use syscall.Exec,
// syscall.ForkExec, syscall.StartProcess, or os.StartProcess by any path,
// alias, dot import, or function value. The returned error names every
// offending package.
//
// Residuals (documented, out of scope for this static rule): arbitrary
// dataflow that smuggles a confined symbol through a struct field, interface,
// or reflection, and a raw syscall.Syscall(SYS_EXECVE, ...). The allowlist and
// the one-call-site invariant in internal/config remain the control.
func Check(start string) error {
	violations, err := Scan(start)
	if err != nil {
		return err
	}
	if len(violations) == 0 {
		return nil
	}

	lines := make([]string, len(violations))
	for i, violation := range violations {
		lines[i] = violation.Error()
	}
	return errors.New(strings.Join(lines, "\n"))
}

// Scan walks every Go package under start and returns the execution-confinement
// violations it finds. Directories named testdata, vendor, node_modules, and
// dot-directories are skipped, so staged fixtures never enter a real-tree scan.
// The module root (the nearest ancestor containing go.mod) determines package
// names.
func Scan(start string) ([]Violation, error) {
	absStart, err := filepath.Abs(start)
	if err != nil {
		return nil, fmt.Errorf("resolve scan root %q: %w", start, err)
	}
	moduleRoot, err := findModuleRoot(absStart)
	if err != nil {
		return nil, err
	}
	moduleName, err := readModuleName(moduleRoot)
	if err != nil {
		return nil, err
	}

	filesByDir := make(map[string][]string)
	err = filepath.WalkDir(absStart, func(file string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if file != absStart && skipDirectory(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(entry.Name(), ".go") {
			dir := filepath.Dir(file)
			filesByDir[dir] = append(filesByDir[dir], file)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", absStart, err)
	}

	dirs := make([]string, 0, len(filesByDir))
	for dir := range filesByDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	var violations []Violation
	for _, dir := range dirs {
		relDir, err := filepath.Rel(moduleRoot, dir)
		if err != nil {
			return nil, fmt.Errorf("resolve package path for %s: %w", dir, err)
		}
		relDir = filepath.ToSlash(relDir)
		if isAllowedPackage(relDir) {
			continue
		}

		pkg := relDir
		if relDir == "." {
			pkg = moduleName
		}

		files := filesByDir[dir]
		sort.Strings(files)
		for _, file := range files {
			relFile, err := filepath.Rel(moduleRoot, file)
			if err != nil {
				return nil, fmt.Errorf("resolve file path for %s: %w", file, err)
			}
			relFile = filepath.ToSlash(relFile)

			src, err := os.ReadFile(file)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", file, err)
			}
			found, err := scanSource(pkg, relFile, src)
			if err != nil {
				return nil, err
			}
			violations = append(violations, found...)
		}
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].Package != violations[j].Package {
			return violations[i].Package < violations[j].Package
		}
		if violations[i].Target != violations[j].Target {
			return violations[i].Target < violations[j].Target
		}
		if violations[i].File != violations[j].File {
			return violations[i].File < violations[j].File
		}
		return violations[i].Line < violations[j].Line
	})
	return violations, nil
}

// scanSource checks one parsed file. The package and file arguments are display
// names only; the parser never needs the file to exist on disk.
func scanSource(pkg, file string, src []byte) ([]Violation, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}

	var violations []Violation
	seen := make(map[string]bool)
	add := func(verb, target string, pos token.Pos) {
		if seen[target] {
			return
		}
		seen[target] = true
		violations = append(violations, Violation{
			Package: pkg,
			Verb:    verb,
			Target:  target,
			File:    file,
			Line:    fset.Position(pos).Line,
		})
	}

	localNames := make(map[string]string)
	dotImports := make(map[string]bool)
	for _, spec := range parsed.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch name {
		case "_":
			// A blank import still links the package.
		case ".":
			dotImports[importPath] = true
		default:
			localNames[name] = importPath
		}
		if importPath == "os/exec" {
			add("imports", "os/exec", spec.Pos())
		}
	}

	// Walk with a parent stack so bare dot-imported identifiers are flagged as
	// values without flagging the same spelling in a declaration position.
	var stack []ast.Node
	ast.Inspect(parsed, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		var parent ast.Node
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}

		switch node := node.(type) {
		case *ast.SelectorExpr:
			if ident, ok := node.X.(*ast.Ident); ok {
				switch localNames[ident.Name] {
				case "syscall":
					switch node.Sel.Name {
					case "Exec", "ForkExec", "StartProcess":
						add("uses", "syscall."+node.Sel.Name, node.Pos())
					}
				case "os":
					if node.Sel.Name == "StartProcess" {
						add("uses", "os.StartProcess", node.Pos())
					}
				case "os/exec":
					switch node.Sel.Name {
					case "Command", "CommandContext":
						add("uses", "os/exec."+node.Sel.Name, node.Pos())
					}
				}
			}
		case *ast.Ident:
			// Dot imports bind bare names: a confined name is as dangerous as a
			// selector, whether called or taken as a function value. The parent
			// check keeps declaration names (func, var, type, field, parameter,
			// label) from matching themselves.
			if target := dotImportTarget(node.Name, dotImports); target != "" && !isDeclaredName(parent, node) {
				add("uses", target, node.Pos())
			}
		}

		stack = append(stack, node)
		return true
	})

	return violations, nil
}

// dotImportTarget maps a bare identifier to its confined target when the file
// dot-imports the package that declares it.
func dotImportTarget(name string, dotImports map[string]bool) string {
	if dotImports["syscall"] {
		switch name {
		case "Exec", "ForkExec", "StartProcess":
			return "syscall." + name
		}
	}
	if dotImports["os"] && name == "StartProcess" {
		return "os.StartProcess"
	}
	if dotImports["os/exec"] {
		switch name {
		case "Command", "CommandContext":
			return "os/exec." + name
		}
	}
	return ""
}

// isDeclaredName reports whether id appears in a declaration/name position
// rather than a value expression, so a package-local symbol spelling a confined
// name is not a false positive even beside a dot import.
func isDeclaredName(parent ast.Node, id *ast.Ident) bool {
	switch parent := parent.(type) {
	case *ast.SelectorExpr:
		return parent.Sel == id
	case *ast.FuncDecl:
		return parent.Name == id
	case *ast.TypeSpec:
		return parent.Name == id
	case *ast.ValueSpec:
		return identInList(id, parent.Names)
	case *ast.Field:
		return identInList(id, parent.Names)
	case *ast.AssignStmt:
		for _, expr := range parent.Lhs {
			if expr == id {
				return true
			}
		}
		return false
	case *ast.KeyValueExpr:
		return parent.Key == id
	case *ast.LabeledStmt:
		return parent.Label == id
	case *ast.BranchStmt:
		return parent.Label == id
	case *ast.ImportSpec:
		return parent.Name == id
	case *ast.TypeAssertExpr:
		return parent.Type == id
	}
	return false
}

func identInList(id *ast.Ident, list []*ast.Ident) bool {
	for _, candidate := range list {
		if candidate == id {
			return true
		}
	}
	return false
}

func isAllowedPackage(relDir string) bool {
	return relDir == AllowedExecPackage ||
		relDir == AllowedClientExecPackage ||
		relDir == AllowedTestExecPackage
}

func skipDirectory(name string) bool {
	switch name {
	case "testdata", "vendor", "node_modules":
		return true
	}
	return strings.HasPrefix(name, ".")
}

func findModuleRoot(start string) (string, error) {
	dir := start
	for {
		if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod at or above %s", start)
		}
		dir = parent
	}
}

func readModuleName(moduleRoot string) (string, error) {
	data, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("read go.mod: %w", err)
	}
	for _, raw := range strings.Split(string(data), "\n") {
		fields := strings.Fields(strings.TrimSpace(raw))
		if len(fields) == 2 && fields[0] == "module" {
			return fields[1], nil
		}
	}
	return "", fmt.Errorf("go.mod in %s has no module directive", moduleRoot)
}
