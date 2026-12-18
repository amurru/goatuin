package permissions

// The permission resolver: walk from a directory, then answer checks.

// Resolver resolves permissions for tool calls by walking the filesystem for
// permission files.
type Resolver struct {
	checker *Checker
}

// NewResolver builds a resolver that walks from workingDir to the root for
// project permissions, and also checks the global file (may be empty).
// workingDir may be empty, meaning the current directory.
func NewResolver(workingDir, globalFile string) *Resolver {
	if workingDir == "" {
		workingDir = "."
	}
	walker := NewWalker(workingDir, globalFile)
	walker.Walk()
	return &Resolver{checker: NewChecker(walker.Rules(), walker.LoadError())}
}

// Check decides whether a tool call is allowed, denied, or needs the user.
func (r *Resolver) Check(call Permissible) CheckResponse {
	return r.checker.Check(call)
}
