// Package history reads Atuin's history database. It ports upstream
// client/src/history.rs and history_format.rs.
//
// The agent never writes Atuin's history: it opens history.db read-only and
// runs no migrations, so an Atuin newer than this client can keep moving the
// schema forward. Only the columns below are read; a database older than
// Atuin 18.13 (no author column) cannot be searched.
package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"

	// Register the pure-Go "sqlite" database/sql driver.
	_ "modernc.org/sqlite"

	"github.com/amurru/goatuin/internal/client/vcs"
)

// Authors that are AI agents, by the name their Atuin integration records.
var knownAgents = []string{
	"amp", "claude-code", "codex", "copilot", "grok", "hermes", "kiro", "omp", "opencode", "pi",
}

// UnknownUser is the user half Atuin gives a legacy hostname that has none.
const UnknownUser = "unknown-user"

const historyColumns = "id, timestamp, duration, exit, command, cwd, session, hostname, author, intent, author_kind"

// AuthorKind is who ran a command, when the entry says so.
type AuthorKind int

const (
	AuthorUser AuthorKind = iota
	AuthorAgent
)

// fromColumn decodes author_kind; nil for a value a newer Atuin added.
func authorKindFromColumn(value int64) *AuthorKind {
	var kind AuthorKind
	switch value {
	case 1:
		kind = AuthorUser
	case 2:
		kind = AuthorAgent
	default:
		return nil
	}
	return &kind
}

// History is one command from Atuin's history.
type History struct {
	// ID is the history ID as Atuin stores it (simple-form UUID).
	ID string
	// Timestamp is when the command started.
	Timestamp time.Time
	// Duration is how long it ran, in nanoseconds; negative while running.
	Duration int64
	// Exit is the exit code; -1 while running.
	Exit    int64
	Command string
	Cwd     string
	Session string
	// Hostname is `<host>:<user>`, though legacy rows may lack the user.
	Hostname string
	// Author is who ran the command: an agent's name, or the user's when
	// nothing else was recorded.
	Author string
	// Intent is the intent an agent stated for running the command.
	Intent     *string
	AuthorKind *AuthorKind
}

// IsAgent reports whether an AI agent ran this command. A recorded kind
// decides. Otherwise a known agent name means an agent, unless it is also the
// username the author defaulted to, so a user called "pi" is not mistaken for
// the agent.
func (h History) IsAgent() bool {
	if h.AuthorKind != nil {
		return *h.AuthorKind == AuthorAgent
	}
	defaulted := h.Hostname
	if host, user, ok := strings.Cut(h.Hostname, ":"); ok {
		if user == UnknownUser {
			defaulted = host
		} else {
			defaulted = user
		}
	}
	for _, agent := range knownAgents {
		if h.Author == agent && h.Author != defaulted {
			return true
		}
	}
	return false
}

// SearchMode is how a query's terms match a command.
type SearchMode int

const (
	// FullText: every term appears as written.
	FullText SearchMode = iota
	// Fuzzy: every term's characters appear in order, not necessarily together.
	Fuzzy
)

// FilterMode is which commands a search considers.
type FilterMode int

const (
	Global FilterMode = iota
	Host
	Session
	Directory
	Workspace
)

// FilterModeFromString maps the tool's filter name to a mode. Unknown names
// have already been rejected by the caller; they decay to Global.
func FilterModeFromString(value string) FilterMode {
	switch value {
	case "host":
		return Host
	case "session":
		return Session
	case "directory":
		return Directory
	case "workspace":
		return Workspace
	default:
		return Global
	}
}

// FilterModeName is the wire name of a filter mode.
func FilterModeName(mode FilterMode) string {
	switch mode {
	case Host:
		return "host"
	case Session:
		return "session"
	case Directory:
		return "directory"
	case Workspace:
		return "workspace"
	default:
		return "global"
	}
}

// Context is where a search runs from; the narrower filter modes scope to it.
type Context struct {
	// Session is $ATUIN_SESSION, empty outside a shell Atuin hooks.
	Session string
	Cwd     string
	// Host is $ATUIN_HOST_NAME, else the machine's hostname.
	Host    string
	VCSRoot *string
}

// CurrentContext reads this process's context the way Atuin does when it
// records a command.
func CurrentContext() Context {
	// PWD keeps the symlinked path the user sees, where os.Getwd resolves it.
	cwd := os.Getenv("PWD")
	if cwd == "" {
		if dir, err := os.Getwd(); err == nil {
			cwd = dir
		}
	}
	host := os.Getenv("ATUIN_HOST_NAME")
	if host == "" {
		if name, err := os.Hostname(); err == nil {
			host = name
		} else {
			host = "unknown-host"
		}
	}
	historyContext := Context{
		Session: os.Getenv("ATUIN_SESSION"),
		Cwd:     cwd,
		Host:    host,
	}
	if root, ok := vcs.Root(cwd); ok {
		historyContext.VCSRoot = &root
	}
	return historyContext
}

// workspaceRoot is the repository when there is one, else the cwd.
func (c Context) workspaceRoot() string {
	if c.VCSRoot != nil {
		return *c.VCSRoot
	}
	return c.Cwd
}

// DB is Atuin's history database, opened read-only.
type DB struct {
	db *sql.DB
}

// Open opens the database at path, waiting up to busyTimeout on a lock. It
// never creates the file.
func Open(ctx context.Context, path string, busyTimeout time.Duration) (*DB, error) {
	params := url.Values{}
	params.Set("mode", "ro")
	params.Set("_busy_timeout", fmt.Sprint(busyTimeout.Milliseconds()))
	escaped := (&url.URL{Path: path}).EscapedPath()
	db, err := sql.Open("sqlite", "file:"+escaped+"?"+params.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &DB{db: db}, nil
}

// Close releases the database handle.
func (d *DB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}

// Last returns the most recently finished command, if any.
func (d *DB) Last(ctx context.Context) (*History, error) {
	row := d.db.QueryRowContext(ctx,
		"SELECT "+historyColumns+" FROM history WHERE duration >= 0 AND deleted_at IS NULL ORDER BY timestamp DESC LIMIT 1")
	history, err := scanHistory(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &history, nil
}

// Search returns the newest run of each distinct command matching query,
// newest first. Fuzzy results are ranked tightest match first instead.
func (d *DB) Search(ctx context.Context, mode SearchMode, filter FilterMode, historyContext Context, query string, limit int64) ([]History, error) {
	var sqlBuilder strings.Builder
	var args []any
	sqlBuilder.WriteString("SELECT " + historyColumns + " FROM history f")
	pushConditions(&sqlBuilder, &args, "f", mode, filter, historyContext, query)
	sqlBuilder.WriteString(" AND NOT EXISTS (SELECT 1 FROM history f2")
	pushConditions(&sqlBuilder, &args, "f2", mode, filter, historyContext, query)
	sqlBuilder.WriteString(" AND f2.command = f.command AND (f2.timestamp, f2.id) > (f.timestamp, f.id)) ORDER BY f.timestamp DESC LIMIT ?")
	args = append(args, limit)

	rows, err := d.db.QueryContext(ctx, sqlBuilder.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []History
	for rows.Next() {
		history, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}
		results = append(results, history)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if mode == Fuzzy {
		return RankFuzzy(query, results), nil
	}
	return results, nil
}

// rowScanner is the common subset of *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanHistory(row rowScanner) (History, error) {
	var history History
	var timestamp int64
	var intent sql.NullString
	var author sql.NullString
	var authorKind sql.NullInt64
	if err := row.Scan(&history.ID, &timestamp, &history.Duration, &history.Exit, &history.Command,
		&history.Cwd, &history.Session, &history.Hostname, &author, &intent, &authorKind); err != nil {
		return History{}, err
	}
	history.Timestamp = time.Unix(0, timestamp)
	history.Author = strings.TrimSpace(author.String)
	if history.Author == "" {
		if _, user, ok := strings.Cut(history.Hostname, ":"); ok {
			history.Author = user
		} else {
			history.Author = history.Hostname
		}
	}
	if intent.Valid && strings.TrimSpace(intent.String) != "" {
		value := intent.String
		history.Intent = &value
	}
	if authorKind.Valid {
		history.AuthorKind = authorKindFromColumn(authorKind.Int64)
	}
	return history, nil
}

// pushConditions appends the WHERE conditions for a search over table,
// binding every value.
func pushConditions(builder *strings.Builder, args *[]any, table string, mode SearchMode, filter FilterMode, historyContext Context, query string) {
	fmt.Fprintf(builder, " WHERE %s.deleted_at IS NULL", table)

	switch filter {
	case Global:
	case Host:
		// hostname is `<host>:<user>`, or a bare `<host>` in rows some
		// importers wrote.
		host := strings.ToLower(historyContext.Host)
		fmt.Fprintf(builder, " AND (lower(%s.hostname) = ?", table)
		*args = append(*args, host)
		fmt.Fprintf(builder, " OR (lower(%s.hostname) >= ?", table)
		*args = append(*args, host+":")
		fmt.Fprintf(builder, " AND lower(%s.hostname) < ?", table)
		*args = append(*args, host+";")
		builder.WriteString("))")
	case Session:
		fmt.Fprintf(builder, " AND %s.session = ?", table)
		*args = append(*args, historyContext.Session)
	case Directory:
		fmt.Fprintf(builder, " AND %s.cwd = ?", table)
		*args = append(*args, historyContext.Cwd)
	case Workspace:
		root := historyContext.workspaceRoot()
		// A bare LIKE 'root%' would also match a sibling sharing the prefix.
		separator := string(os.PathSeparator)
		prefix := root
		if !strings.HasSuffix(prefix, separator) {
			prefix += separator
		}
		fmt.Fprintf(builder, " AND (%s.cwd = ?", table)
		*args = append(*args, root)
		fmt.Fprintf(builder, " OR %s.cwd LIKE ?", table)
		*args = append(*args, escapeLike(prefix)+"%")
		builder.WriteString(` ESCAPE '\')`)
	}

	for _, term := range strings.Fields(query) {
		// Smart case, as Atuin's search: a term with an uppercase letter
		// matches case-sensitively.
		if hasUppercase(term) {
			var pattern string
			if mode == FullText {
				pattern = "*" + escapeGlob(term) + "*"
			} else {
				pattern = spread(term, "*", escapeGlob)
			}
			fmt.Fprintf(builder, " AND %s.command GLOB ?", table)
			*args = append(*args, pattern)
		} else {
			var pattern string
			if mode == FullText {
				pattern = "%" + escapeLike(term) + "%"
			} else {
				pattern = spread(term, "%", escapeLike)
			}
			fmt.Fprintf(builder, " AND %s.command LIKE ?", table)
			*args = append(*args, pattern)
			builder.WriteString(` ESCAPE '\'`)
		}
	}
}

func hasUppercase(term string) bool {
	for _, r := range term {
		if unicode.IsUpper(r) {
			return true
		}
	}
	return false
}

// spread escapes term's characters and puts wildcard around and between them:
// %a%b%.
func spread(term, wildcard string, escape func(string) string) string {
	var builder strings.Builder
	builder.WriteString(wildcard)
	for _, r := range term {
		builder.WriteString(escape(string(r)))
		builder.WriteString(wildcard)
	}
	return builder.String()
}

// escapeLike escapes LIKE's wildcards for ESCAPE '\'.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	return strings.ReplaceAll(s, "_", `\_`)
}

// escapeGlob escapes GLOB's wildcards by wrapping each in a character class.
func escapeGlob(s string) string {
	var builder strings.Builder
	for _, r := range s {
		switch r {
		case '*', '?', '[':
			builder.WriteByte('[')
			builder.WriteRune(r)
			builder.WriteByte(']')
		default:
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

// HasFuzzyTerms reports whether fuzzy and full-text search can differ for
// query: only when it has a term.
func HasFuzzyTerms(query string) bool {
	return len(strings.Fields(query)) > 0
}

// RankFuzzy ranks results tightest match first: by the shortest span of each
// command that holds the query's characters in order. A command that does not
// hold them sorts last.
func RankFuzzy(query string, results []History) []History {
	if len(results) == 0 {
		return results
	}
	var queryChars []rune
	for _, term := range strings.Fields(query) {
		queryChars = append(queryChars, []rune(term)...)
	}
	if len(queryChars) == 0 {
		return results
	}

	spans := make([]int, len(results))
	for i, history := range results {
		if from, to, ok := minSpan(queryChars, []rune(history.Command)); ok {
			spans[i] = to - from + 1
		} else {
			spans[i] = math.MaxInt
		}
	}
	// Sort indices by span, stable, then rebuild: sort.SliceStable's
	// comparator indexes the evolving slice, so a parallel table keyed by
	// original index would desynchronize.
	order := make([]int, len(results))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return spans[order[a]] < spans[order[b]] })
	ranked := make([]History, len(results))
	for i, original := range order {
		ranked[i] = results[original]
	}
	return ranked
}

// minSpan returns the shortest window of command containing query's runes in
// order (smallest start on ties, like the upstream minspan crate).
func minSpan(query, command []rune) (int, int, bool) {
	bestFrom, bestTo := -1, -1
	bestSpan := math.MaxInt
	for start := 0; start < len(command); start++ {
		if command[start] != query[0] {
			continue
		}
		matched := 1
		end := start
		for end < len(command) && matched < len(query) {
			end++
			if end < len(command) && command[end] == query[matched] {
				matched++
			}
		}
		if matched == len(query) && end-start+1 < bestSpan {
			bestFrom, bestTo, bestSpan = start, end, end-start+1
		}
	}
	return bestFrom, bestTo, bestFrom >= 0
}
