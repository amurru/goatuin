package tools

// File tools: read_file, edit_file, write_file; plus atuin_history and
// load_skill, which share the Executor's session dependencies.

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/amurru/goatuin/internal/client/filetracker"
	"github.com/amurru/goatuin/internal/client/history"
	"github.com/amurru/goatuin/internal/client/snapshots"
)

// Executor runs client tools with their session-scoped dependencies.
type Executor struct {
	// FileTracker remembers what was read for freshness checks before edits.
	FileTracker *filetracker.Tracker
	// Snapshot backs up a file before its first change this session. May be
	// nil (snapshots disabled).
	Snapshot *snapshots.Store
	// History opens Atuin's history database for atuin_history. May be nil.
	History *history.DB
	// Skills loads a skill's interpolated content for load_skill. May be nil.
	Skills SkillLoader
}

// SkillLoader loads and interpolates a skill's content by name, substituting
// the optional arguments.
type SkillLoader func(name string, arguments *string) (string, error)

// snapshotBeforeChange backs up the original content of a file about to be
// modified. A missing file is recorded as a tombstone, so undo can remove a
// file the agent creates.
func (e *Executor) snapshotBeforeChange(path string) error {
	if e.Snapshot == nil {
		return nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			_, err = e.Snapshot.EnsureTombstone(path)
			return err
		}
		return err
	}
	_, err = e.Snapshot.EnsureSnapshot(path, content)
	return err
}

// ExecuteRead ports ReadToolCall::execute.
func (e *Executor) ExecuteRead(call ReadCall) Outcome {
	path := call.ResolvedPath()

	info, err := os.Stat(path)
	if err != nil {
		return Errorf("Error: file does not exist: %s", path)
	}
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return Errorf("Error: could not read directory: %s", path)
		}
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		return Success("Directory contents:\n" + strings.Join(names, "\n"))
	}

	file, err := os.Open(path)
	if err != nil {
		return Errorf("Error opening file: %v", err)
	}
	defer file.Close()

	var all []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		all = append(all, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return Errorf("Error reading file: %v", err)
	}

	start := int(call.Offset)
	if start > len(all) {
		start = len(all)
	}
	end := start + int(call.Limit)
	if end > len(all) {
		end = len(all)
	}
	lines := all[start:end]

	firstLineNo := int(call.Offset) + 1
	lastLineNo := firstLineNo + max(len(lines)-1, 0)
	width := len(fmt.Sprintf("%d", max(lastLineNo, 1)))

	var numbered strings.Builder
	for i, line := range lines {
		if i > 0 {
			numbered.WriteByte('\n')
		}
		fmt.Fprintf(&numbered, "%*d\t%s", width, firstLineNo+i, line)
	}

	if numbered.Len() > 100_000 {
		return Errorf(
			"Error: file is too large to read (%d bytes in %d lines); use read_file with offset and a smaller limit to read a subset of the file",
			numbered.Len(), len(lines))
	}
	return Success(numbered.String())
}

// unseenChanges is the error for changing a file the model has not read, or
// read before it last changed: either way the change could discard content the
// model never saw.
func (e *Executor) unseenChanges(path string) *Outcome {
	tracker := e.FileTracker
	if tracker == nil {
		tracker = &filetracker.Tracker{}
	}
	freshness, err := tracker.CheckFreshness(path)
	if err == nil {
		switch freshness {
		case filetracker.Fresh:
			return nil
		case filetracker.NotRead:
			outcome := Errorf("File has not been read yet. Read it first before changing it.")
			return &outcome
		case filetracker.Stale:
			outcome := Errorf("File has been modified since read, either by the user or by a linter. Read it again before attempting to change it.")
			return &outcome
		}
	}
	outcome := Errorf("Error checking file state: %v", err)
	return &outcome
}

// ExecuteEdit ports EditToolCall::execute. It returns the new content on
// success so the caller can refresh the tracker.
func (e *Executor) ExecuteEdit(call EditCall) (Outcome, []byte) {
	resolved := call.ResolvedPath()

	info, err := os.Stat(resolved)
	if err != nil {
		return Errorf("Error: file does not exist: %s", resolved), nil
	}
	if info.IsDir() {
		return Errorf("Error: path is a directory, not a file: %s", resolved), nil
	}
	if call.OldString == "" {
		return Errorf("old_string must not be empty. To create a new file, use write_file instead."), nil
	}
	if changed := e.unseenChanges(resolved); changed != nil {
		return *changed, nil
	}

	raw, err := os.ReadFile(resolved)
	if err != nil {
		return Errorf("Error reading file: %v", err), nil
	}
	content := string(raw)

	matchCount := strings.Count(content, call.OldString)
	if matchCount == 0 {
		return Errorf(
			"old_string not found in %s. Make sure it matches exactly, including whitespace and indentation.",
			resolved), nil
	}
	if matchCount > 1 && !call.ReplaceAll {
		return Errorf(
			"Found %d matches of old_string in %s, but replace_all is false. Either provide more context to make the match unique, or set replace_all to true.",
			matchCount, resolved), nil
	}

	var newContent string
	if call.ReplaceAll {
		newContent = strings.ReplaceAll(content, call.OldString, call.NewString)
	} else {
		newContent = strings.Replace(content, call.OldString, call.NewString, 1)
	}
	newBytes := []byte(newContent)

	if err := e.snapshotBeforeChange(resolved); err != nil {
		return Errorf("Error writing snapshot: %v", err), nil
	}
	if err := snapshots.AtomicWriteFile(resolved, newBytes); err != nil {
		return Errorf("Error writing file: %v", err), nil
	}

	verb := "occurrence"
	if matchCount != 1 {
		verb = "occurrences"
	}
	return Success(fmt.Sprintf(
		"Edited %s: replaced %d %s of old_string with new_string.", resolved, matchCount, verb)), newBytes
}

// ExecuteWrite ports WriteToolCall::execute.
func (e *Executor) ExecuteWrite(call WriteCall) (Outcome, []byte) {
	resolved := call.ResolvedPath()

	info, err := os.Stat(resolved)
	if err == nil && info.IsDir() {
		return Errorf("Error: path is a directory, not a file: %s", resolved), nil
	}
	existed := err == nil
	if existed && !call.Overwrite {
		return Errorf(
			"File already exists: %s. Set overwrite to true to replace it, or use edit_file to make targeted changes.",
			resolved), nil
	}
	if existed {
		if changed := e.unseenChanges(resolved); changed != nil {
			return *changed, nil
		}
	}

	contentBytes := []byte(call.Content)
	if err := e.snapshotBeforeChange(resolved); err != nil {
		return Errorf("Error writing snapshot: %v", err), nil
	}
	if err := snapshots.AtomicWriteFile(resolved, contentBytes); err != nil {
		return Errorf("Error writing file: %v", err), nil
	}

	verb := "Created"
	if existed {
		verb = "Overwrote"
	}
	return Success(fmt.Sprintf("%s %s (%d lines).", verb, resolved, countLines(call.Content))), contentBytes
}

// countLines matches Rust's str::lines().count().
func countLines(content string) int {
	if content == "" {
		return 0
	}
	lines := strings.Count(content, "\n")
	if !strings.HasSuffix(content, "\n") {
		lines++
	}
	return lines
}

// ExecuteHistory ports AtuinHistoryToolCall::execute.
func (e *Executor) ExecuteHistory(ctx context.Context, call HistoryCall) Outcome {
	if e.History == nil {
		return Errorf("History search is unavailable: the history database could not be opened")
	}
	historyContext := history.CurrentContext()

	searchMode := history.Global
	if len(call.FilterModes) > 0 {
		searchMode = history.FilterModeFromString(call.FilterModes[0])
	}
	if searchMode == history.Session && historyContext.Session == "" {
		return Errorf("Session-scoped search is unavailable: $ATUIN_SESSION is not set, so there is no shell session to scope to. Use another filter mode.")
	}

	fetch := call.Limit + 1
	search := func(mode history.SearchMode) ([]history.History, error) {
		return e.History.Search(ctx, mode, searchMode, historyContext, call.Query, fetch)
	}

	results, err := search(history.FullText)
	if err != nil {
		return Errorf("History search failed: %v", err)
	}
	results = history.RankFuzzy(call.Query, results)

	pageSize := int(call.Limit)
	exact := len(results)
	if int64(exact) <= call.Limit && history.HasFuzzyTerms(call.Query) {
		loose, err := search(history.Fuzzy)
		if err != nil {
			return Errorf("History search failed: %v", err)
		}
		results = fillWithLoose(results, loose, pageSize+1)
	}
	truncated := len(results) > pageSize
	if len(results) > pageSize {
		results = results[:pageSize]
	}

	if len(results) == 0 {
		var hints []string
		if call.Query != "" {
			hints = append(hints, "query terms are AND-ed, so try fewer or shorter terms")
		}
		if searchMode != history.Global {
			hints = append(hints, "widen the scope to 'global'")
		}
		message := fmt.Sprintf("No history entries matched query %q (scope: %s).", call.Query, history.FilterModeName(searchMode))
		if len(hints) > 0 {
			message += fmt.Sprintf(" To find more: %s.", strings.Join(hints, "; "))
		}
		return Success(message)
	}

	offset := history.LocalOffset()
	formatted := make([]string, len(results))
	for i, entry := range results {
		formatted[i] = history.FormatHistorySearchResult(i+1, entry, offset)
	}
	if exact < len(results) {
		which := "The rest"
		if exact == 0 {
			which = "No command contains the query as written; these"
		}
		notice := fmt.Sprintf("[%s only match fuzzily: the query's letters appear in order, not necessarily together.]", which)
		formatted = append(formatted[:exact], append([]string{notice}, formatted[exact:]...)...)
	}
	if truncated {
		advice := "Refine the query or raise `limit` to see others."
		if call.Limit >= MaxHistoryResults {
			advice = "That is the maximum page size; refine the query to narrow them."
		}
		formatted = append(formatted, fmt.Sprintf("[Showing the first %d matches; more exist. %s]", pageSize, advice))
	}
	return Success(strings.Join(formatted, "\n"))
}

func fillWithLoose(results, loose []history.History, size int) []history.History {
	for _, entry := range loose {
		if len(results) >= size {
			break
		}
		duplicate := false
		for _, existing := range results {
			if existing.Command == entry.Command {
				duplicate = true
				break
			}
		}
		if !duplicate {
			results = append(results, entry)
		}
	}
	return results
}

// ExecuteLoadSkill loads a skill through the injected loader.
func (e *Executor) ExecuteLoadSkill(call LoadSkillCall) Outcome {
	if e.Skills == nil {
		return Errorf("Skills are unavailable in this session")
	}
	content, err := e.Skills(call.SkillName, nil)
	if err != nil {
		return Errorf("%v", err)
	}
	return Success(content)
}
