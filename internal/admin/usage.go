package admin

// Usage metrics and charts (P3-10): per-model token totals over a 7/30/90-day
// range, a stacked chart as server-rendered inline SVG (the CSP forbids inline
// scripts and styles, so no client chart library and no style attributes), and
// a per-model table with totals and averages. Provider cost is shown only when
// the provider reported it; a missing cost renders as "-" (D25).

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/amurru/goatuin/internal/store"
)

const (
	// defaultUsageRangeDays is the page's range when none (or an invalid one)
	// is requested.
	defaultUsageRangeDays = 30
	// usageSeriesPalette is the number of .series-N fill colours defined in
	// admin.css. Series indices cycle modulo it, so a ninth model still gets a
	// colour instead of an unfilled (black) segment.
	usageSeriesPalette = 8
)

// usageRangeChoices are the picker's ranges, in display order.
var usageRangeChoices = []int{7, 30, 90}

// usageRangeOption is one range-picker link.
type usageRangeOption struct {
	Days   int
	Active bool
}

// usageModelRow is one table row, pre-formatted for the template.
type usageModelRow struct {
	Model    string
	Series   int
	Days     int
	Requests string
	Input    string
	Output   string
	Cached   string
	Creation string
	Total    string
	Average  string
	Cost     string
}

// usageView is the P3-10 template payload.
type usageView struct {
	RangeDays int
	Ranges    []usageRangeOption
	Since     string
	Today     string
	Empty     bool
	HasCost   bool
	Chart     usageChart
	Models    []usageModelRow
	Totals    usageModelRow
}

// usageChart is the SVG geometry, computed in Go because a template cannot do
// arithmetic and the CSP forbids styling attributes.
type usageChart struct {
	Width      int
	Height     int
	PlotX      float64
	PlotY      float64
	PlotWidth  float64
	PlotHeight float64
	PlotRight  float64
	XLabelY    float64
	Bars       []usageBar
	Grid       []usageGridLine
	XLabels    []usageAxisLabel
	Legend     []usageLegend
}

// usageBar is one day's stack.
type usageBar struct {
	Segments []usageSegment
}

// usageSegment is one model's slice of a day's stack.
type usageSegment struct {
	X, Y, Width, Height float64
	Series              int
	Title               string
}

// usageGridLine is a horizontal value line and its axis label.
type usageGridLine struct {
	Y     float64
	Label string
}

// usageAxisLabel is one day tick under the plot.
type usageAxisLabel struct {
	X    float64
	Text string
}

// usageLegend is one chart legend entry.
type usageLegend struct {
	Model  string
	Series int
}

// getUsage renders the P3-10 page for the requested range.
func (app *App) getUsage(writer http.ResponseWriter, request *http.Request, session store.AdminSession) {
	data, err := app.baseData(request, session, "Usage")
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	rangeDays := parseUsageRange(request.URL.Query().Get("range"))
	now := app.now()
	since := now.AddDate(0, 0, -(rangeDays - 1))
	aggregate, err := app.store.DailyAggregate(request.Context(), since)
	if err != nil {
		app.internalError(writer, request, err)
		return
	}
	data.Usage = buildUsageView(store.SummarizeUsage(aggregate), rangeDays, since, now)
	app.render(writer, request, http.StatusOK, "usage", data)
}

// parseUsageRange accepts exactly the picker's ranges; anything else is the
// default.
func parseUsageRange(raw string) int {
	days, err := strconv.Atoi(raw)
	if err != nil {
		return defaultUsageRangeDays
	}
	for _, choice := range usageRangeChoices {
		if days == choice {
			return days
		}
	}
	return defaultUsageRangeDays
}

// buildUsageView turns the store summary into the page payload, including the
// chart geometry.
func buildUsageView(summary store.UsageSummary, rangeDays int, since, now time.Time) *usageView {
	view := &usageView{
		RangeDays: rangeDays,
		Since:     since.UTC().Format("2006-01-02"),
		Today:     now.UTC().Format("2006-01-02"),
		HasCost:   summary.HasCost,
	}
	for _, days := range usageRangeChoices {
		view.Ranges = append(view.Ranges, usageRangeOption{Days: days, Active: days == rangeDays})
	}

	series := make(map[string]int, len(summary.Models))
	var totalTokens, totalRequests, totalInput, totalOutput, totalCached, totalCreation int
	for index, model := range summary.Models {
		seriesIndex := index % usageSeriesPalette
		series[model.ModelAlias] = seriesIndex
		view.Models = append(view.Models, usageModelRow{
			Model:    model.ModelAlias,
			Series:   seriesIndex,
			Days:     model.Days,
			Requests: strconv.Itoa(model.RequestCount),
			Input:    strconv.Itoa(model.InputTokens),
			Output:   strconv.Itoa(model.OutputTokens),
			Cached:   strconv.Itoa(model.CachedTokens),
			Creation: strconv.Itoa(model.CacheCreationTokens),
			Total:    strconv.Itoa(model.TotalTokens),
			Average:  formatAverage(model.AverageTokensPerDay()),
			Cost:     formatCost(model.ProviderCostMicros),
		})
		totalTokens += model.TotalTokens
		totalRequests += model.RequestCount
		totalInput += model.InputTokens
		totalOutput += model.OutputTokens
		totalCached += model.CachedTokens
		totalCreation += model.CacheCreationTokens
	}
	view.Totals = usageModelRow{
		Model:    "All models",
		Days:     len(summary.Days),
		Requests: strconv.Itoa(totalRequests),
		Input:    strconv.Itoa(totalInput),
		Output:   strconv.Itoa(totalOutput),
		Cached:   strconv.Itoa(totalCached),
		Creation: strconv.Itoa(totalCreation),
		Total:    strconv.Itoa(totalTokens),
		Average:  formatAverage(averageOf(totalTokens, len(summary.Days))),
		Cost:     formatCost(summary.TotalCostMicros),
	}

	view.Empty = totalTokens == 0
	if !view.Empty {
		view.Chart = buildUsageChart(summary, since, now, series)
	}
	return view
}

// averageOf divides with the same zero guard as UsageModelTotal.
func averageOf(total, days int) float64 {
	if days == 0 {
		return 0
	}
	return float64(total) / float64(days)
}

// Chart geometry: a 720-unit viewBox scales to the page width through CSS.
const (
	chartWidth       = 720
	chartHeight      = 240
	chartInsetLeft   = 56.0
	chartInsetRight  = 8.0
	chartInsetTop    = 12.0
	chartInsetBottom = 28.0
)

// buildUsageChart lays out one stacked bar per day of the range (empty days
// included, so the x axis is a real time axis).
func buildUsageChart(summary store.UsageSummary, since, now time.Time, series map[string]int) usageChart {
	chart := usageChart{
		Width:      chartWidth,
		Height:     chartHeight,
		PlotX:      chartInsetLeft,
		PlotY:      chartInsetTop,
		PlotWidth:  chartWidth - chartInsetLeft - chartInsetRight,
		PlotHeight: chartHeight - chartInsetTop - chartInsetBottom,
		PlotRight:  chartWidth - chartInsetRight,
		XLabelY:    chartHeight - 8,
	}
	if summary.MaxDayTokens <= 0 {
		return chart
	}

	// Continuous day axis: the whole selected range, not only days with data.
	start := startOfDay(since)
	end := startOfDay(now)
	var days []string
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		days = append(days, day.Format("2006-01-02"))
	}
	if len(days) == 0 {
		days = []string{end.Format("2006-01-02")}
	}

	byDay := make(map[string]store.UsageDayTotal, len(summary.Days))
	for _, day := range summary.Days {
		byDay[day.Day] = day
	}

	slot := chart.PlotWidth / float64(len(days))
	barWidth := slot * 0.8
	if barWidth < 1 {
		barWidth = 1
	}
	bottom := chart.PlotY + chart.PlotHeight
	scale := chart.PlotHeight / float64(summary.MaxDayTokens)

	for index, day := range days {
		bar := usageBar{}
		cursor := 0.0
		if entry, ok := byDay[day]; ok {
			for _, model := range entry.Models {
				height := float64(model.Tokens) * scale
				bar.Segments = append(bar.Segments, usageSegment{
					X:      round1(chart.PlotX + float64(index)*slot + (slot-barWidth)/2),
					Y:      round1(bottom - cursor - height),
					Width:  round1(barWidth),
					Height: round1(height),
					Series: series[model.ModelAlias],
					Title:  fmt.Sprintf("%s %s: %d tokens", model.ModelAlias, day, model.Tokens),
				})
				cursor += height
			}
		}
		chart.Bars = append(chart.Bars, bar)
	}

	for _, fraction := range []float64{0, 0.5, 1} {
		chart.Grid = append(chart.Grid, usageGridLine{
			Y:     round1(bottom - chart.PlotHeight*fraction),
			Label: compactTokens(int(math.Round(float64(summary.MaxDayTokens) * fraction))),
		})
	}

	step := 1
	if len(days) > 6 {
		step = (len(days) + 5) / 6
	}
	for index, day := range days {
		if index%step != 0 && index != len(days)-1 {
			continue
		}
		chart.XLabels = append(chart.XLabels, usageAxisLabel{
			X:    round1(chart.PlotX + (float64(index)+0.5)*slot),
			Text: day[5:],
		})
	}

	for _, model := range summary.Models {
		chart.Legend = append(chart.Legend, usageLegend{Model: model.ModelAlias, Series: series[model.ModelAlias]})
	}
	return chart
}

// round1 keeps SVG coordinates short and deterministic.
func round1(value float64) float64 {
	return math.Round(value*10) / 10
}

// formatAverage renders the per-day average with one decimal.
func formatAverage(value float64) string {
	return strconv.FormatFloat(value, 'f', 1, 64)
}

// compactTokens abbreviates an axis label (1234 -> 1.2k).
func compactTokens(value int) string {
	switch {
	case value >= 1_000_000:
		return strconv.FormatFloat(float64(value)/1e6, 'f', 1, 64) + "M"
	case value >= 1_000:
		return strconv.FormatFloat(float64(value)/1e3, 'f', 1, 64) + "k"
	default:
		return strconv.Itoa(value)
	}
}

// formatCost renders provider cost micros as dollars; 0 means "not reported"
// and renders as "-" (D25).
func formatCost(micros int64) string {
	if micros <= 0 {
		return "-"
	}
	return "$" + strconv.FormatFloat(float64(micros)/1e6, 'f', -1, 64)
}
