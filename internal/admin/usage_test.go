package admin

// Usage page tests (P3-10 acceptance): seeded events across three models and
// forty days render totals matching the SQL aggregate, the range picker
// filters, 90-day retention keeps the rollups, the empty state renders, and the
// chart is CSP-clean inline SVG.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

// usageClock is the fixed "today" of these tests.
func usageClock() *fakeClock {
	return newFakeClock(time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC))
}

// usageRow extracts one usage table row by its data-model marker.
func usageRow(t *testing.T, body, model string) string {
	t.Helper()
	marker := `data-model="` + model + `"`
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("no usage row for %q in body:\n%s", model, body)
	}
	end := strings.Index(body[start:], "</tr>")
	if end < 0 {
		t.Fatalf("unterminated usage row for %q", model)
	}
	return body[start : start+end]
}

// rowCells returns the trimmed text of every <td> in a row.
func rowCells(row string) []string {
	var cells []string
	rest := row
	for {
		start := strings.Index(rest, "<td>")
		if start < 0 {
			return cells
		}
		rest = rest[start+len("<td>"):]
		end := strings.Index(rest, "</td>")
		if end < 0 {
			return cells
		}
		value := strings.TrimSpace(rest[:end])
		value = strings.TrimPrefix(value, "<code>")
		value = strings.TrimSuffix(value, "</code>")
		cells = append(cells, strings.TrimSpace(value))
		rest = rest[end+len("</td>"):]
	}
}

// seedUsage inserts one event, failing the test on error.
func seedUsage(t *testing.T, env *shellEnv, event store.UsageEvent) {
	t.Helper()
	if err := env.store.Insert(context.Background(), event); err != nil {
		t.Fatalf("Insert usage event: %v", err)
	}
}

// sqlUsageTotals sums the SQL aggregate per model, independent of the page code.
func sqlUsageTotals(t *testing.T, env *shellEnv, since time.Time) map[string]store.UsageDaily {
	t.Helper()
	rows, err := env.store.DailyAggregate(context.Background(), since)
	if err != nil {
		t.Fatalf("DailyAggregate: %v", err)
	}
	totals := make(map[string]store.UsageDaily)
	for _, row := range rows {
		total := totals[row.ModelAlias]
		total.ModelAlias = row.ModelAlias
		total.InputTokens += row.InputTokens
		total.OutputTokens += row.OutputTokens
		total.CachedTokens += row.CachedTokens
		total.CacheCreationTokens += row.CacheCreationTokens
		total.RequestCount += row.RequestCount
		total.ProviderCostMicros += row.ProviderCostMicros
		totals[row.ModelAlias] = total
	}
	return totals
}

func TestUsagePageSeededTotalsMatchSQLSums(t *testing.T) {
	clock := usageClock()
	env := newShellEnv(t, func(options *AppOptions) { options.Now = clock.Now })
	env.login(t)

	aliases := []string{"alpha", "beta", "gamma"}
	for day := 0; day < 40; day++ {
		timestamp := clock.Now().AddDate(0, 0, -day)
		for index, alias := range aliases {
			event := store.UsageEvent{
				TS:                  timestamp,
				ModelAlias:          alias,
				InputTokens:         10*(day+1) + index,
				OutputTokens:        5*(day+1) + index,
				CachedTokens:        day + index,
				CacheCreationTokens: index,
			}
			if index == 0 {
				event.ProviderCostMicros = int64((day + 1) * 100)
			}
			seedUsage(t, env, event)
		}
	}

	body := readShellBody(t, env.get(t, "/admin/usage?range=90"))
	since := clock.Now().AddDate(0, 0, -89)
	totals := sqlUsageTotals(t, env, since)
	if len(totals) != 3 {
		t.Fatalf("SQL aggregate models = %d, want 3", len(totals))
	}

	for _, alias := range aliases {
		total := totals[alias]
		expectedTotal := total.InputTokens + total.OutputTokens + total.CachedTokens + total.CacheCreationTokens
		cells := rowCells(usageRow(t, body, alias))
		want := []string{
			alias,
			"40", // active days
			strconv.Itoa(total.RequestCount),
			strconv.Itoa(total.InputTokens),
			strconv.Itoa(total.OutputTokens),
			strconv.Itoa(total.CachedTokens),
			strconv.Itoa(total.CacheCreationTokens),
			strconv.Itoa(expectedTotal),
			strconv.FormatFloat(float64(expectedTotal)/40, 'f', 1, 64),
			"-", // no provider cost for beta/gamma; alpha is replaced below
		}
		if alias == "alpha" {
			want[9] = formatCost(total.ProviderCostMicros)
		}
		if strings.Join(cells, "|") != strings.Join(want, "|") {
			t.Errorf("%s row = %v, want %v (SQL sums %+v)", alias, cells, want, total)
		}
	}

	// The totals row is the SQL sums of every model.
	var allRequests, allInput, allOutput, allCached, allCreation, allCost int
	for _, total := range totals {
		allRequests += total.RequestCount
		allInput += total.InputTokens
		allOutput += total.OutputTokens
		allCached += total.CachedTokens
		allCreation += total.CacheCreationTokens
		allCost += int(total.ProviderCostMicros)
	}
	allTokens := allInput + allOutput + allCached + allCreation
	totalCells := rowCells(usageRow(t, body, "total"))
	wantTotal := []string{
		"All models", "40",
		strconv.Itoa(allRequests),
		strconv.Itoa(allInput), strconv.Itoa(allOutput), strconv.Itoa(allCached), strconv.Itoa(allCreation),
		strconv.Itoa(allTokens),
		strconv.FormatFloat(float64(allTokens)/40, 'f', 1, 64),
		formatCost(int64(allCost)),
	}
	if strings.Join(totalCells, "|") != strings.Join(wantTotal, "|") {
		t.Errorf("totals row = %v, want %v", totalCells, wantTotal)
	}

	// The chart carries one titled segment per seeded (day, model) bucket.
	chartBody := body[strings.Index(body, `<svg class="usage-chart"`):]
	if got := strings.Count(chartBody, "<title>"); got != 120 {
		t.Errorf("chart segments = %d, want 120", got)
	}
	// A sampled title carries the exact per-day per-model tokens.
	sampleDay := clock.Now().AddDate(0, 0, -5).Format("2006-01-02")
	sampleTokens := (10 * 6) + (5 * 6) + 5 // alpha on day 5: input+output+cached
	if needle := fmt.Sprintf("<title>alpha %s: %d tokens</title>", sampleDay, sampleTokens); !strings.Contains(body, needle) {
		t.Errorf("chart missing %q", needle)
	}
}

func TestUsageRangePicker(t *testing.T) {
	clock := usageClock()
	env := newShellEnv(t, func(options *AppOptions) { options.Now = clock.Now })
	env.login(t)
	seedUsage(t, env, store.UsageEvent{TS: clock.Now(), ModelAlias: "recent", InputTokens: 1})
	seedUsage(t, env, store.UsageEvent{TS: clock.Now().AddDate(0, 0, -20), ModelAlias: "older", InputTokens: 2})

	cases := []struct {
		query      string
		wantOld    bool
		activeDays string
	}{
		{"7", false, "7"},
		{"30", true, "30"},
		{"90", true, "90"},
		{"bogus", true, "30"}, // invalid falls back to the default
	}
	for _, testCase := range cases {
		body := readShellBody(t, env.get(t, "/admin/usage?range="+testCase.query))
		if strings.Contains(body, "older") != testCase.wantOld {
			t.Errorf("range=%s: 20-day-old model shown = %t, want %t", testCase.query, !testCase.wantOld, testCase.wantOld)
		}
		if !strings.Contains(body, "recent") {
			t.Errorf("range=%s: today's model missing", testCase.query)
		}
		active := fmt.Sprintf(`href="/admin/usage?range=%s" class="active"`, testCase.activeDays)
		if !strings.Contains(body, active) {
			t.Errorf("range=%s: picker does not mark %s days active", testCase.query, testCase.activeDays)
		}
	}
}

func TestUsageRetentionKeepsRollups(t *testing.T) {
	clock := usageClock()
	env := newShellEnv(t, func(options *AppOptions) { options.Now = clock.Now })
	env.login(t)

	oldTimestamp := clock.Now().AddDate(0, 0, -100)
	seedUsage(t, env, store.UsageEvent{
		TS: oldTimestamp, ModelAlias: "archived", InputTokens: 100, OutputTokens: 10, ProviderCostMicros: 500,
	})
	seedUsage(t, env, store.UsageEvent{TS: clock.Now(), ModelAlias: "fresh", InputTokens: 5})

	retainer, ok := env.store.(store.Retainer)
	if !ok {
		t.Fatal("admin store does not implement store.Retainer")
	}
	result, err := retainer.Prune(context.Background(), store.DefaultRetentionPolicy())
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if result.UsageEventsRolledUp != 1 || result.UsageEventsDeleted != 1 {
		t.Fatalf("prune = %+v, want 1 rolled up and deleted", result)
	}

	// The raw event is gone but its day survives in the rollup.
	rolled, err := env.store.DailyAggregate(context.Background(), oldTimestamp)
	if err != nil {
		t.Fatalf("DailyAggregate after prune: %v", err)
	}
	found := false
	for _, row := range rolled {
		if row.ModelAlias == "archived" && row.Day == oldTimestamp.Format("2006-01-02") {
			found = true
			if row.InputTokens != 100 || row.OutputTokens != 10 || row.ProviderCostMicros != 500 {
				t.Fatalf("rolled-up row = %+v, want 100/10/500", row)
			}
		}
	}
	if !found {
		t.Fatalf("rollup for the pruned day is missing: %+v", rolled)
	}

	// A second sweep neither loses nor double-counts it.
	if _, err := retainer.Prune(context.Background(), store.DefaultRetentionPolicy()); err != nil {
		t.Fatalf("second Prune: %v", err)
	}
	again, err := env.store.DailyAggregate(context.Background(), oldTimestamp)
	if err != nil {
		t.Fatalf("DailyAggregate after second prune: %v", err)
	}
	for _, row := range again {
		if row.ModelAlias == "archived" && row.InputTokens != 100 {
			t.Fatalf("second prune changed the rollup: %+v", row)
		}
	}

	// The page still renders the retained recent data.
	body := readShellBody(t, env.get(t, "/admin/usage"))
	if !strings.Contains(body, "fresh") {
		t.Error("usage page lost the recent model after retention")
	}
}

func TestUsageEmptyState(t *testing.T) {
	clock := usageClock()
	env := newShellEnv(t, func(options *AppOptions) { options.Now = clock.Now })
	env.login(t)

	response := env.get(t, "/admin/usage")
	body := readShellBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("usage page = %d, want 200", response.StatusCode)
	}
	if !strings.Contains(body, "No usage recorded in the selected range.") {
		t.Errorf("empty state missing:\n%s", body)
	}
	if strings.Contains(body, "<svg") {
		t.Error("empty state rendered a chart")
	}
	if !strings.Contains(body, "range=90") {
		t.Error("range picker missing in the empty state")
	}
}

func TestUsagePageIsCSPClean(t *testing.T) {
	clock := usageClock()
	env := newShellEnv(t, func(options *AppOptions) { options.Now = clock.Now })
	env.login(t)
	seedUsage(t, env, store.UsageEvent{TS: clock.Now(), ModelAlias: "fast", InputTokens: 3, OutputTokens: 2})

	body := readShellBody(t, env.get(t, "/admin/usage"))
	if !strings.Contains(body, `<svg class="usage-chart"`) {
		t.Fatal("usage page has no inline SVG chart")
	}
	for _, forbidden := range []string{"style=", "<script", "<style"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("usage page contains %q (CSP forbids inline scripts/styles)", forbidden)
		}
	}
}

func TestParseUsageRange(t *testing.T) {
	cases := map[string]int{
		"7": 7, "30": 30, "90": 90,
		"": 30, "8": 30, "91": 30, "-7": 30, "x": 30,
	}
	for input, want := range cases {
		if got := parseUsageRange(input); got != want {
			t.Errorf("parseUsageRange(%q) = %d, want %d", input, got, want)
		}
	}
}

func TestFormatCost(t *testing.T) {
	cases := map[int64]string{
		0:         "-",
		-5:        "-",
		1:         "$0.000001",
		1_500_000: "$1.5",
		1_234_567: "$1.234567",
	}
	for input, want := range cases {
		if got := formatCost(input); got != want {
			t.Errorf("formatCost(%d) = %q, want %q", input, got, want)
		}
	}
}

// TestUsageSeriesPaletteCycles guards the fix for a ninth model: series indices
// wrap modulo the palette size so every segment and legend swatch keeps a fill.
func TestUsageSeriesPaletteCycles(t *testing.T) {
	clock := usageClock()
	day := clock.Now().Format("2006-01-02")
	var rows []store.UsageDaily
	for index := 0; index < usageSeriesPalette+1; index++ {
		rows = append(rows, store.UsageDaily{
			Day: day, ModelAlias: fmt.Sprintf("model-%02d", index), InputTokens: index + 1,
		})
	}
	summary := store.SummarizeUsage(rows)
	view := buildUsageView(summary, 7, clock.Now().AddDate(0, 0, -6), clock.Now())

	if len(view.Models) != usageSeriesPalette+1 {
		t.Fatalf("models = %d, want %d", len(view.Models), usageSeriesPalette+1)
	}
	if got := view.Models[usageSeriesPalette].Series; got != 0 {
		t.Errorf("model %d series = %d, want 0 (palette cycles)", usageSeriesPalette, got)
	}
	if got := view.Chart.Legend[usageSeriesPalette].Series; got != 0 {
		t.Errorf("legend %d series = %d, want 0", usageSeriesPalette, got)
	}
	for _, bar := range view.Chart.Bars {
		for _, segment := range bar.Segments {
			if segment.Series < 0 || segment.Series >= usageSeriesPalette {
				t.Errorf("segment series = %d, outside the palette 0..%d", segment.Series, usageSeriesPalette-1)
			}
		}
	}
}

// TestUsageChartGeometryIsBounded guards the SVG math: every segment stays
// inside the plot and the stack never exceeds the daily maximum.
func TestUsageChartGeometryIsBounded(t *testing.T) {
	clock := usageClock()
	summary := store.SummarizeUsage([]store.UsageDaily{
		{Day: clock.Now().Format("2006-01-02"), ModelAlias: "b", InputTokens: 30},
		{Day: clock.Now().Format("2006-01-02"), ModelAlias: "a", InputTokens: 20},
	})
	series := map[string]int{"a": 0, "b": 1}
	chart := buildUsageChart(summary, clock.Now().AddDate(0, 0, -6), clock.Now(), series)

	bottom := chart.PlotY + chart.PlotHeight
	for _, bar := range chart.Bars {
		stacked := 0.0
		for _, segment := range bar.Segments {
			if segment.Y < chart.PlotY || segment.Y+segment.Height > bottom+0.05 {
				t.Errorf("segment escapes the plot: %+v", segment)
			}
			if segment.Width <= 0 || segment.Height <= 0 {
				t.Errorf("degenerate segment: %+v", segment)
			}
			stacked += segment.Height
		}
		if stacked > chart.PlotHeight+0.05 {
			t.Errorf("stack %v exceeds plot height %v", stacked, chart.PlotHeight)
		}
	}
	if got := len(chart.Bars); got != 7 {
		t.Errorf("bars = %d, want one per day of the 7-day range", got)
	}
	if math.Abs(chart.Bars[len(chart.Bars)-1].Segments[0].Height-chart.PlotHeight*0.4) > 0.2 {
		t.Errorf("model a segment height = %v, want 40%% of the plot", chart.Bars[len(chart.Bars)-1].Segments[0].Height)
	}
}
