package main

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// renderMarkdown renders results as one table per kind of measurement. Values
// are printed from the JSON fields without further arithmetic.
func renderMarkdown(results []Result) string {
	var b strings.Builder
	label := func(r Result) string { return metaLabel(r.Meta, "") }
	table := func(title string, header []string, rows [][]string) {
		if len(rows) == 0 {
			return
		}
		fmt.Fprintf(&b, "### %s\n\n| %s |\n|%s\n", title, strings.Join(header, " | "), strings.Repeat("---|", len(header)))
		for _, row := range rows {
			fmt.Fprintf(&b, "| %s |\n", strings.Join(row, " | "))
		}
		b.WriteString("\n")
	}
	f1 := func(v float64) string { return fmt.Sprintf("%.1f", v) }
	f0 := func(v float64) string { return fmt.Sprintf("%.0f", v) }

	var submit, delivery, drain, chaos [][]string
	type drainGroup struct {
		scenario, settings string
		rates              []float64
	}
	var groups []*drainGroup
	byKey := map[string]*drainGroup{}
	for _, r := range results {
		if s := r.Submit; s != nil {
			rate := "closed loop"
			if s.Rate > 0 {
				rate = f0(s.Rate) + "/s"
			}
			submit = append(submit, []string{r.Scenario, label(r), rate, strconv.Itoa(s.Concurrency), f0(s.WindowSeconds),
				strconv.Itoa(s.Accepted), strconv.Itoa(s.Errors), f1(s.PerSecond), f1(s.Latency.P50), f1(s.Latency.P95), f1(s.Latency.P99)})
		}
		if d := r.Delivery; d != nil {
			delivery = append(delivery, []string{r.Scenario, label(r), strconv.Itoa(d.Succeeded), strconv.Itoa(d.Unfinished), strconv.Itoa(d.Dead),
				f1(d.EndToEnd.P50), f1(d.EndToEnd.P95), f1(d.EndToEnd.P99), f1(d.EndToEnd.Max), f1(d.InWindowRate)})
		}
		if d := r.Drain; d != nil {
			drain = append(drain, []string{r.Scenario, label(r), f1(d.WindowSeconds), strconv.Itoa(d.BacklogStart), strconv.Itoa(d.BacklogEnd),
				strconv.Itoa(d.Succeeded), f1(d.PerSecond), strconv.FormatBool(d.BacklogDrained)})
			key := r.Scenario + "\x00" + metaLabel(r.Meta, "repeat")
			g, ok := byKey[key]
			if !ok {
				g = &drainGroup{scenario: r.Scenario, settings: metaLabel(r.Meta, "repeat")}
				byKey[key] = g
				groups = append(groups, g)
			}
			g.rates = append(g.rates, d.PerSecond)
		}
		if c := r.Chaos; c != nil {
			chaos = append(chaos, []string{r.Scenario, label(r), c.WorkerID, f1(c.KilledAfter), strconv.Itoa(c.HeldAtKill), strconv.Itoa(c.Recovered),
				f1(c.RecoverySeconds), strconv.Itoa(c.StuckRunning), strconv.Itoa(c.WithoutSuccess)})
		}
	}
	table("API submit (POST /v1/messages, measured window only)",
		[]string{"scenario", "settings", "target rate", "concurrency", "window s", "accepted", "errors", "accepted/s", "p50 ms", "p95 ms", "p99 ms"}, submit)
	table("End-to-end delivery (message created_at to successful finished_at)",
		[]string{"scenario", "settings", "succeeded", "unfinished", "dead", "p50 ms", "p95 ms", "p99 ms", "max ms", "succeeded/s in window"}, delivery)
	table("Backlog drain (deliveries/s against the fakereceiver)",
		[]string{"scenario", "settings", "window s", "backlog at start", "backlog at end", "succeeded", "succeeded/s", "backlog ran out"}, drain)
	var spread [][]string
	for _, g := range groups {
		slices.Sort(g.rates)
		spread = append(spread, []string{g.scenario, g.settings, strconv.Itoa(len(g.rates)), f1(g.rates[0]), f1(median(g.rates)), f1(g.rates[len(g.rates)-1])})
	}
	table("Backlog drain across repeats (succeeded/s)",
		[]string{"scenario", "settings", "runs", "min", "median", "max"}, spread)
	table("Chaos: kill -9 of one worker during load",
		[]string{"scenario", "settings", "worker", "killed after s", "rows held", "held rows succeeded", "recovery s", "still running", "messages without success"}, chaos)

	for _, r := range results {
		for _, w := range r.Warnings {
			fmt.Fprintf(&b, "- **Warning** (%s %s): %s\n", r.Scenario, label(r), w)
		}
	}
	return b.String()
}

// metaLabel renders meta as sorted key=value pairs, leaving out skip.
func metaLabel(meta map[string]string, skip string) string {
	keys := slices.Sorted(maps.Keys(meta))
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != skip {
			parts = append(parts, k+"="+meta[k])
		}
	}
	return strings.Join(parts, " ")
}

// median of a sorted, non-empty sample (mean of the middle two for even sizes).
func median(sorted []float64) float64 {
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}
