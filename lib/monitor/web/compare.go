package web

// Phase 3: session comparison. /compare loads two recorded sessions and
// overlays their key series (network peers, tunnels, bandwidth) so a
// before/after change — e.g. a go-i2p commit — can be read off one page.
//
// The two sessions are aligned by *relative* time (each session's own start
// as t=0), because a comparison run is usually shorter or longer than the
// baseline it is measured against. The diff table reports per-series
// min/mean/max for each session and the delta of the means.
//
// Stdlib only, no JavaScript: the overlay reuses the same SVG chart renderer
// as the live and history pages.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// compareView is the /compare page model.
type compareView struct {
	Title          string
	NavNote        string
	RefreshSecs    int
	Sessions       []string
	SessionA       string
	SessionB       string
	Charts         []Chart
	Rows           []compareRow
	Note           string
	HasComparison  bool
	SessionDirNote string
}

// compareRow is one line of the diff table: a series, its stats in each
// session, and the delta of the means.
type compareRow struct {
	Series    string
	MinA      string
	MeanA     string
	MaxA      string
	MinB      string
	MeanB     string
	MaxB      string
	DeltaMean string
}

// handleCompare serves the session-comparison page. With fewer than two
// sessions recorded it explains that; with two it overlays their network
// series and prints the diff table.
func (s *Server) handleCompare(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/compare" {
		http.NotFound(w, r)
		return
	}
	view := compareView{
		Title:          "compare",
		NavNote:        "session comparison",
		RefreshSecs:    int(s.cfg.PollInterval / time.Second),
		SessionDirNote: s.cfg.SessionDir,
	}
	q := r.URL.Query()
	sessions := ListSessions(s.cfg.SessionDir)
	view.Sessions = sessions
	a := q.Get("a")
	b := q.Get("b")
	if a == "" && len(sessions) >= 2 {
		a = sessions[len(sessions)-1] // oldest
	}
	if b == "" && len(sessions) >= 1 {
		b = sessions[0] // newest
	}
	if a != "" && !safeSessionID(a) {
		a = ""
	}
	if b != "" && !safeSessionID(b) {
		b = ""
	}
	if a == "" || b == "" || a == b {
		view.Note = "pick two different recorded sessions to compare (e.g. /compare?a=<old>&b=<new>)"
		s.render(w, "compare.html", view)
		return
	}
	view.SessionA, view.SessionB = a, b

	recA, err := OpenSessionReader(s.cfg.SessionDir, a)
	if err != nil {
		view.Note = "cannot read session " + a + ": " + err.Error()
		s.render(w, "compare.html", view)
		return
	}
	defer recA.Close()
	recB, err := OpenSessionReader(s.cfg.SessionDir, b)
	if err != nil {
		view.Note = "cannot read session " + b + ": " + err.Error()
		s.render(w, "compare.html", view)
		return
	}
	defer recB.Close()

	netA := recA.NetworkHistory()
	netB := recB.NetworkHistory()
	if len(netA) == 0 || len(netB) == 0 {
		view.Note = fmt.Sprintf("sessions %s (%d network samples) and %s (%d network samples) — a comparison needs network samples in both",
			a, len(netA), b, len(netB))
		s.render(w, "compare.html", view)
		return
	}

	// Align by relative time from each session's first network sample.
	view.Charts = append(view.Charts,
		compareChart("Peers (aligned by session start)", netA, netB, "known", func(n *NetworkTotals) *float64 { return i64p(n.KnownPeers) }, formatCount),
		compareChart("Peers (aligned by session start)", netA, netB, "active", func(n *NetworkTotals) *float64 { return i64p(n.ActivePeers) }, formatCount),
		compareChart("Tunnels (aligned by session start)", netA, netB, "inbound", func(n *NetworkTotals) *float64 { return i64p(n.TunnelsInbound) }, formatCount),
		compareChart("Tunnels (aligned by session start)", netA, netB, "outbound", func(n *NetworkTotals) *float64 { return i64p(n.TunnelsOutbound) }, formatCount),
		compareChart("Bandwidth (aligned by session start)", netA, netB, "in 1s", func(n *NetworkTotals) *float64 { return n.BWInbound1s }, formatBytesPerSecValue),
		compareChart("Bandwidth (aligned by session start)", netA, netB, "out 1s", func(n *NetworkTotals) *float64 { return n.BWOutbound1s }, formatBytesPerSecValue),
	)

	// Diff table over the same series.
	series := []struct {
		name string
		pick func(*NetworkTotals) *float64
	}{
		{"known peers", func(n *NetworkTotals) *float64 { return i64p(n.KnownPeers) }},
		{"active peers", func(n *NetworkTotals) *float64 { return i64p(n.ActivePeers) }},
		{"tunnels inbound", func(n *NetworkTotals) *float64 { return i64p(n.TunnelsInbound) }},
		{"tunnels outbound", func(n *NetworkTotals) *float64 { return i64p(n.TunnelsOutbound) }},
		{"bw in 1s", func(n *NetworkTotals) *float64 { return n.BWInbound1s }},
		{"bw out 1s", func(n *NetworkTotals) *float64 { return n.BWOutbound1s }},
	}
	for _, sr := range series {
		statsA := seriesStatsOf(netA, sr.pick)
		statsB := seriesStatsOf(netB, sr.pick)
		row := compareRow{Series: sr.name}
		if statsA.ok {
			row.MinA, row.MeanA, row.MaxA = formatCount(statsA.min), formatCount(statsA.mean), formatCount(statsA.max)
		}
		if statsB.ok {
			row.MinB, row.MeanB, row.MaxB = formatCount(statsB.min), formatCount(statsB.mean), formatCount(statsB.max)
		}
		if statsA.ok && statsB.ok {
			row.DeltaMean = formatCount(statsB.mean - statsA.mean)
		}
		view.Rows = append(view.Rows, row)
	}

	view.HasComparison = true
	s.render(w, "compare.html", view)
}

// seriesStats is the min/mean/max of the non-nil values of one series.
type seriesStats struct {
	ok   bool
	min  float64
	mean float64
	max  float64
}

func seriesStatsOf(history []*NetworkTotals, pick func(*NetworkTotals) *float64) seriesStats {
	var st seriesStats
	var sum float64
	var count int
	for _, n := range history {
		v := pick(n)
		if v == nil {
			continue
		}
		if !st.ok {
			st = seriesStats{ok: true, min: *v, max: *v}
		}
		if *v < st.min {
			st.min = *v
		}
		if *v > st.max {
			st.max = *v
		}
		// Divide by the number of values actually summed, not by the index
		// into the full history: a nil gap would otherwise deflate the mean.
		sum += *v
		count++
		st.mean = sum / float64(count)
	}
	return st
}

// compareMaxPoints bounds the x-axis resolution of a comparison chart. The
// axis is seconds-since-session-start, so a one-slot-per-second axis would
// allocate ~86k points for a single day of history (and six charts per page)
// regardless of how few samples exist. Bucketing to a fixed point count keeps
// the page cheap for long sessions while staying well above what the SVG can
// actually draw.
const compareMaxPoints = 240

// compareChart overlays one series from both sessions on a shared x axis of
// seconds-since-session-start. Each session gets its own colour so the two
// lines stay distinguishable even when the series name matches.
func compareChart(title string, netA, netB []*NetworkTotals, series string, pick func(*NetworkTotals) *float64, format func(float64) string) Chart {
	t0A := netA[0].CollectedAt
	t0B := netB[0].CollectedAt
	valsA := alignedSeries(netA, t0A, pick)
	valsB := alignedSeries(netB, t0B, pick)

	// One shared x axis covering both sessions, labelled in minutes.
	maxSec := 0
	for _, v := range valsA {
		if v.sec > maxSec {
			maxSec = v.sec
		}
	}
	for _, v := range valsB {
		if v.sec > maxSec {
			maxSec = v.sec
		}
	}

	// Bucket width in seconds, chosen so the axis never exceeds
	// compareMaxPoints slots. bucketSec is at least 1, so short sessions keep
	// their per-second resolution.
	bucketSec := (maxSec + compareMaxPoints) / compareMaxPoints
	if bucketSec < 1 {
		bucketSec = 1
	}
	n := maxSec/bucketSec + 1

	labels := make([]string, n)
	for i := range labels {
		labels[i] = fmt.Sprintf("%dm", (i*bucketSec)/60)
	}
	// Place each sample in its bucket, keeping the last sample seen in a
	// bucket (alignedSeries is sorted ascending, so later overwrites earlier).
	place := func(vals []alignedPoint) []*float64 {
		out := make([]*float64, n)
		for _, v := range vals {
			b := v.sec / bucketSec
			if b >= n {
				b = n - 1
			}
			val := v.val
			out[b] = &val
		}
		return out
	}
	return Chart{
		Title:  title,
		Labels: labels,
		Series: []Series{
			{Name: series + " (A)", Color: colorFor(0), Values: place(valsA)},
			{Name: series + " (B)", Color: colorFor(3), Values: place(valsB)},
		},
		FormatValue: format,
	}
}

// alignedPoint is one sample placed at seconds-since-session-start.
type alignedPoint struct {
	sec int
	val float64
}

// alignedSeries maps a session's samples onto its own relative timeline.
// Samples sharing a second collapse to the last one seen.
func alignedSeries(history []*NetworkTotals, t0 time.Time, pick func(*NetworkTotals) *float64) []alignedPoint {
	var out []alignedPoint
	seen := map[int]bool{}
	for _, n := range history {
		v := pick(n)
		if v == nil {
			continue
		}
		sec := int(n.CollectedAt.Sub(t0) / time.Second)
		if sec < 0 {
			continue
		}
		if seen[sec] {
			// Replace the earlier value at the same second.
			for i := len(out) - 1; i >= 0; i-- {
				if out[i].sec == sec {
					out = append(out[:i], out[i+1:]...)
					break
				}
			}
		}
		seen[sec] = true
		out = append(out, alignedPoint{sec: sec, val: *v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].sec < out[j].sec })
	return out
}

// handleAPICompare serves the comparison as JSON:
// /api/compare lists sessions; /api/compare?a=<id>&b=<id> returns both
// sessions' network series with relative timestamps and the diff stats.
func (s *Server) handleAPICompare(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/compare" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	q := r.URL.Query()
	a, b := q.Get("a"), q.Get("b")
	if a == "" || b == "" {
		enc.Encode(map[string]interface{}{"sessions": ListSessions(s.cfg.SessionDir)})
		return
	}
	if !safeSessionID(a) || !safeSessionID(b) {
		w.WriteHeader(http.StatusBadRequest)
		enc.Encode(map[string]string{"error": "bad session id"})
		return
	}
	recA, err := OpenSessionReader(s.cfg.SessionDir, a)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		enc.Encode(map[string]string{"error": "cannot read session: " + err.Error()})
		return
	}
	defer recA.Close()
	recB, err := OpenSessionReader(s.cfg.SessionDir, b)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		enc.Encode(map[string]string{"error": "cannot read session: " + err.Error()})
		return
	}
	defer recB.Close()

	netA, netB := recA.NetworkHistory(), recB.NetworkHistory()
	series := []string{"known_peers", "active_peers", "tunnels_inbound", "tunnels_outbound", "bw_in_1s", "bw_out_1s"}
	pick := map[string]func(*NetworkTotals) *float64{
		"known_peers":      func(n *NetworkTotals) *float64 { return i64p(n.KnownPeers) },
		"active_peers":     func(n *NetworkTotals) *float64 { return i64p(n.ActivePeers) },
		"tunnels_inbound":  func(n *NetworkTotals) *float64 { return i64p(n.TunnelsInbound) },
		"tunnels_outbound": func(n *NetworkTotals) *float64 { return i64p(n.TunnelsOutbound) },
		"bw_in_1s":         func(n *NetworkTotals) *float64 { return n.BWInbound1s },
		"bw_out_1s":        func(n *NetworkTotals) *float64 { return n.BWOutbound1s },
	}
	side := func(rec *Recorder) map[string]interface{} {
		net := rec.NetworkHistory()
		out := map[string]interface{}{"network": net}
		if len(net) > 0 {
			t0 := net[0].CollectedAt
			rel := map[string][]alignedPoint{}
			for _, name := range series {
				rel[name] = alignedSeries(net, t0, pick[name])
			}
			out["relative"] = rel
		}
		return out
	}
	stats := map[string]interface{}{}
	for _, name := range series {
		stA := seriesStatsOf(netA, pick[name])
		stB := seriesStatsOf(netB, pick[name])
		entry := map[string]interface{}{}
		if stA.ok {
			entry["a"] = map[string]float64{"min": stA.min, "mean": stA.mean, "max": stA.max}
		}
		if stB.ok {
			entry["b"] = map[string]float64{"min": stB.min, "mean": stB.mean, "max": stB.max}
		}
		if stA.ok && stB.ok {
			entry["delta_mean"] = stB.mean - stA.mean
		}
		stats[name] = entry
	}
	enc.Encode(map[string]interface{}{
		"a":      a,
		"b":      b,
		"series": strings.Join(series, ","),
		"a_data": side(recA),
		"b_data": side(recB),
		"stats":  stats,
	})
}
