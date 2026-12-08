package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type metricEvent struct {
	TimeMs   int64          `json:"t_ms"`
	Scenario string         `json:"scenario"`
	Kind     string         `json:"kind"`
	Adapter  string         `json:"adapter"`
	Detail   map[string]any `json:"detail"`
	Value    float64        `json:"value"`
}

type summaryRow struct {
	Label       string
	Scenario    string
	Variant     string
	Acked       float64
	Lost        float64
	AvgOrP50Ms  float64
	P95OrMaxMs  float64
	P99Ms       float64
	FrozenMs    float64
	Pauses      float64
	LinkSetupMs float64
	AvgRssMB    float64
	ProxyIn     float64
	ProxyOut    float64
	ProxyDrop   float64
}

func num(m map[string]any, key string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	v, ok := m[key].(float64)
	return v, ok
}

func num0(m map[string]any, key string) float64 {
	v, _ := num(m, key)
	return v
}

func str(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func loadSummaries(dir string) ([]summaryRow, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)

	var rows []summaryRow
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ev metricEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Kind != "summary" {
				continue
			}

			variant := str(ev.Detail, "label")
			if variant == "" {
				variant = ev.Adapter
			}
			if variant == "" {
				variant = "-"
			}
			label := ev.Scenario
			if variant != "-" {
				label += " (" + variant + ")"
			}

			acked := num0(ev.Detail, "acked")
			if acked == 0 {
				if a, ok := num(ev.Detail, "acked_delta_a"); ok {
					acked = a + num0(ev.Detail, "acked_delta_b")
				} else if a, ok := num(ev.Detail, "a_acked"); ok {
					acked = a + num0(ev.Detail, "b_acked")
				} else if _, ok := num(ev.Detail, "a_avg_rtt_us"); ok {
					acked = ev.Value
				}
			}

			lost := num0(ev.Detail, "lost")
			if lost == 0 {
				if a, ok := num(ev.Detail, "lost_delta_a"); ok {
					lost = a + num0(ev.Detail, "lost_delta_b")
				} else if a, ok := num(ev.Detail, "a_lost"); ok {
					lost = a + num0(ev.Detail, "b_lost")
				}
			}

			avgOrP50 := num0(ev.Detail, "p50_ms")
			if avgOrP50 == 0 {
				if a, ok := num(ev.Detail, "avg_rtt_ms_a"); ok {
					avgOrP50 = (a + num0(ev.Detail, "avg_rtt_ms_b")) / 2.0
				} else if a, ok := num(ev.Detail, "a_avg_rtt_us"); ok {
					avgOrP50 = (a + num0(ev.Detail, "b_avg_rtt_us")) / 2000.0
				}
			}

			p95OrMax := num0(ev.Detail, "p95_ms")
			if p95OrMax == 0 {
				if a, ok := num(ev.Detail, "max_rtt_ms_a"); ok {
					b := num0(ev.Detail, "max_rtt_ms_b")
					if b > a {
						p95OrMax = b
					} else {
						p95OrMax = a
					}
				}
			}

			var avgRssMB float64
			if ra, ok := num(ev.Detail, "rss_kb_a"); ok {
				avgRssMB = (ra + num0(ev.Detail, "rss_kb_b")) / 2048.0
			}

			rows = append(rows, summaryRow{
				Label:       label,
				Scenario:    ev.Scenario,
				Variant:     variant,
				Acked:       acked,
				Lost:        lost,
				AvgOrP50Ms:  avgOrP50,
				P95OrMaxMs:  p95OrMax,
				P99Ms:       num0(ev.Detail, "p99_ms"),
				FrozenMs:    num0(ev.Detail, "frozen_ms"),
				Pauses:      num0(ev.Detail, "pauses"),
				LinkSetupMs: num0(ev.Detail, "link_setup_ms"),
				AvgRssMB:    avgRssMB,
				ProxyIn:     num0(ev.Detail, "proxy_in"),
				ProxyOut:    num0(ev.Detail, "proxy_out"),
				ProxyDrop:   num0(ev.Detail, "proxy_drop"),
			})
		}
		_ = f.Close()
	}
	return rows, nil
}

type panelSpec struct {
	title  string
	series []string
	colors []string
	unit   string
	vals   func(summaryRow) []float64
}

func writeSVG(outPath, title string, rows []summaryRow) error {
	if len(rows) == 0 {
		return fmt.Errorf("no summary rows to plot")
	}
	if title == "" {
		title = "juice-ice-adapter E2E Summary"
	}

	panels := []panelSpec{
		{
			title:  "RTT (Avg/P50, P95/Max, P99 ms)",
			series: []string{"Avg/P50", "P95/Max", "P99"},
			colors: []string{"#3b82f6", "#f59e0b", "#ef4444"},
			unit:   "ms",
			vals:   func(r summaryRow) []float64 { return []float64{r.AvgOrP50Ms, r.P95OrMaxMs, r.P99Ms} },
		},
		{
			title:  "Packet Loss & Pauses (>=150 ms)",
			series: []string{"Lost", "Pauses"},
			colors: []string{"#ef4444", "#8b5cf6"},
			unit:   "",
			vals:   func(r summaryRow) []float64 { return []float64{r.Lost, r.Pauses} },
		},
	}

	hasFrozen, hasSetup := false, false
	for _, r := range rows {
		if r.FrozenMs > 0 {
			hasFrozen = true
		}
		if r.LinkSetupMs > 0 || r.AvgRssMB > 0 {
			hasSetup = true
		}
	}
	if hasFrozen {
		panels = append(panels, panelSpec{
			title:  "Lockstep Frozen Time (ms)",
			series: []string{"Frozen"},
			colors: []string{"#0ea5e9"},
			unit:   "ms",
			vals:   func(r summaryRow) []float64 { return []float64{r.FrozenMs} },
		})
	}
	if hasSetup {
		panels = append(panels, panelSpec{
			title:  "Link Setup (ms) & Avg RSS (MB)",
			series: []string{"SetupMs", "RSS_MB"},
			colors: []string{"#10b981", "#6366f1"},
			unit:   "",
			vals:   func(r summaryRow) []float64 { return []float64{r.LinkSetupMs, r.AvgRssMB} },
		})
	}

	const (
		width    = 1020
		padLeft  = 290
		padRight = 80
		padTop   = 44
		panelGap = 32
		barAreaW = width - padLeft - padRight
	)

	rowSlotH := 42
	if len(rows) > 6 {
		rowSlotH = 34
	}
	plotH := len(rows)*rowSlotH + 8
	if plotH < 120 {
		plotH = 120
	}
	panelH := plotH + 46
	totalH := padTop + len(panels)*panelH + (len(panels)-1)*panelGap + 30

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" font-family="Segoe UI, Arial, sans-serif">`, width, totalH, width, totalH)
	b.WriteString(`<rect width="100%" height="100%" fill="#ffffff"/>`)
	fmt.Fprintf(&b, `<text x="20" y="26" font-size="16" font-weight="600" fill="#111827">%s</text>`, html.EscapeString(title))

	y := padTop
	for _, p := range panels {
		maxVal := 1.0
		for _, r := range rows {
			for _, v := range p.vals(r) {
				if v > maxVal {
					maxVal = v
				}
			}
		}

		fmt.Fprintf(&b, `<text x="20" y="%d" font-size="13" font-weight="600" fill="#1f2937">%s</text>`, y+16, html.EscapeString(p.title))
		lx := width - len(p.series)*85 - 20
		for i, name := range p.series {
			fmt.Fprintf(&b, `<rect x="%d" y="%d" width="10" height="10" fill="%s" rx="2"/>`, lx, y+6, p.colors[i])
			fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="11" fill="#374151">%s</text>`, lx+14, y+15, html.EscapeString(name))
			lx += 85
		}

		plotY := y + 28
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" fill="#f9fafb" stroke="#e5e7eb"/>`, padLeft, plotY, barAreaW, plotH)

		for g := 0; g <= 4; g++ {
			gx := padLeft + (barAreaW*g)/4
			gv := maxVal * float64(g) / 4.0
			fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#e5e7eb" stroke-dasharray="2,2"/>`, gx, plotY, gx, plotY+plotH)
			fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="10" text-anchor="middle" fill="#6b7280">%.0f%s</text>`, gx, plotY+plotH+12, gv, html.EscapeString(p.unit))
		}

		rowH := float64(plotH) / float64(len(rows))
		barH := (rowH - 8) / float64(len(p.series))
		if barH < 4 {
			barH = 4
		}
		if barH > 14 {
			barH = 14
		}

		for ri, r := range rows {
			ry := float64(plotY) + float64(ri)*rowH + 4
			fmt.Fprintf(&b, `<text x="%d" y="%.1f" font-size="11" text-anchor="end" fill="#111827">%s</text>`, padLeft-10, ry+rowH/2-1, html.EscapeString(r.Label))
			vs := p.vals(r)
			for si, v := range vs {
				bw := (v / maxVal) * float64(barAreaW)
				by := ry + float64(si)*barH
				fmt.Fprintf(&b, `<rect x="%d" y="%.1f" width="%.1f" height="%.1f" fill="%s" rx="2"/>`, padLeft, by, bw, barH-1, p.colors[si])
				if v > 0 {
					fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="10" fill="#374151">%.1f</text>`, float64(padLeft)+bw+4, by+barH-2, v)
				}
			}
		}

		y += panelH + panelGap
	}

	b.WriteString(`</svg>`)
	return os.WriteFile(outPath, []byte(b.String()), 0o644)
}

func filterRows(rows []summaryRow, substr string) []summaryRow {
	if substr == "" {
		return rows
	}
	needle := strings.ToLower(substr)
	var out []summaryRow
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.Label), needle) {
			out = append(out, r)
		}
	}
	return out
}

func main() {
	dir := flag.String("dir", os.Getenv("JUICE_METRICS_DIR"), "directory containing *.jsonl files")
	svgOut := flag.String("svg", "", "optional output path for SVG summary chart")
	filter := flag.String("filter", "", "optional case-insensitive substring filter for scenario/variant")
	title := flag.String("title", "", "optional SVG chart title")
	flag.Parse()

	if *dir == "" {
		fmt.Fprintln(os.Stderr, "usage: go run ./cmd/report -dir <JUICE_METRICS_DIR> [-filter substr] [-title text] [-svg report.svg]")
		os.Exit(2)
	}

	rows, err := loadSummaries(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load %s: %v\n", *dir, err)
		os.Exit(1)
	}
	rows = filterRows(rows, *filter)

	fmt.Println("| Scenario | Variant | Acked | Lost | Avg/P50 (ms) | P95/Max (ms) | P99 (ms) | Frozen (ms) | Pauses | Setup (ms) | RSS (MB) | Proxy In/Out/Drop |")
	fmt.Println("|---|---|---|---|---|---|---|---|---|---|---|---|")
	for _, r := range rows {
		fmt.Printf("| %s | %s | %.0f | %.0f | %.1f | %.1f | %.1f | %.1f | %.0f | %.0f | %.1f | %.0f/%.0f/%.0f |\n",
			r.Scenario, r.Variant, r.Acked, r.Lost,
			r.AvgOrP50Ms, r.P95OrMaxMs, r.P99Ms, r.FrozenMs, r.Pauses,
			r.LinkSetupMs, r.AvgRssMB,
			r.ProxyIn, r.ProxyOut, r.ProxyDrop,
		)
	}

	if *svgOut != "" {
		if err := writeSVG(*svgOut, *title, rows); err != nil {
			fmt.Fprintf(os.Stderr, "write svg %s: %v\n", *svgOut, err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "wrote SVG chart to %s\n", *svgOut)
	}
}
