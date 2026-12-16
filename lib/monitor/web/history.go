package web

// Phase 2 views: time travel over recorded sessions. The /history page
// replays a recorded session's charts with a time-range selector, and the
// CSV export endpoints turn any recorded series into a spreadsheet file.
// Everything is query-parameter driven — no JavaScript, shareable URLs.

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"go-i2p-testnet/lib/monitor/i2pcontrol"
)

// timeRange presets offered by the selector, in display order.
var timeRangePresets = []struct {
	key   string
	label string
	d     time.Duration
}{
	{"5m", "last 5 min", 5 * time.Minute},
	{"15m", "last 15 min", 15 * time.Minute},
	{"1h", "last hour", time.Hour},
	{"6h", "last 6 hours", 6 * time.Hour},
	{"24h", "last 24 hours", 24 * time.Hour},
	{"all", "everything", 0},
}

// rangeOption is one preset as the template shows it.
type rangeOption struct {
	Key      string
	Label    string
	Selected bool
}

// parseTimeRange reads ?from=&to= (RFC3339 or "2006-01-02 15:04") or
// ?range=<preset>. Returns the inclusive window; a zero to means "now".
// Invalid input falls back to the "all" preset rather than erroring.
func parseTimeRange(q url.Values, now time.Time) (from, to time.Time, preset string) {
	to = now
	from = time.Time{}
	preset = "all"
	if v := q.Get("to"); v != "" {
		if t, err := parseFlexibleTime(v); err == nil {
			to = t
		}
	}
	if v := q.Get("from"); v != "" {
		if t, err := parseFlexibleTime(v); err == nil {
			from = t
			preset = "custom"
		}
	} else if v := q.Get("range"); v != "" {
		for _, p := range timeRangePresets {
			if p.key == v {
				preset = p.key
				if p.d > 0 {
					from = now.Add(-p.d)
				}
				break
			}
		}
	}
	if !from.IsZero() && from.After(to) {
		from, to = to, from
	}
	return from, to, preset
}

// parseFlexibleTime accepts the two formats the selector and API use.
func parseFlexibleTime(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("bad time %q", v)
}

// inRange reports whether t falls inside [from, to] (zero bounds open).
func inRange(t, from, to time.Time) bool {
	if !from.IsZero() && t.Before(from) {
		return false
	}
	if !to.IsZero() && t.After(to) {
		return false
	}
	return true
}

// historyView is the /history page model.
type historyView struct {
	Title          string
	NavNote        string
	RefreshSecs    int
	SessionID      string
	Sessions       []string
	FromText       string
	ToText         string
	Preset         string
	RangeOpts      []rangeOption
	Charts         []Chart
	Samples        int
	Routers        int
	Events         []EventRow
	HasSession     bool
	Note           string
	SessionDirNote string
}

// handleHistory serves the time-travel page. With no session selected it
// lists the recorded sessions; with one selected it replays its charts
// filtered to the requested time range.
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/history" {
		http.NotFound(w, r)
		return
	}
	view := historyView{
		Title:          "history",
		NavNote:        "recorded sessions",
		RefreshSecs:    int(s.cfg.PollInterval / time.Second),
		SessionDirNote: s.cfg.SessionDir,
	}
	q := r.URL.Query()
	sessions := ListSessions(s.cfg.SessionDir)
	view.Sessions = sessions
	id := q.Get("session")
	if id == "" && len(sessions) > 0 {
		id = sessions[0] // newest
	}
	if id != "" && !safeSessionID(id) {
		id = ""
	}
	if id == "" {
		view.Note = "no recorded sessions yet — sessions are written under " + s.cfg.SessionDir + " while the dashboard runs"
		s.render(w, "history.html", view)
		return
	}
	view.SessionID = id
	rec, err := OpenSessionReader(s.cfg.SessionDir, id)
	if err != nil {
		view.Note = "cannot read session " + id + ": " + err.Error()
		s.render(w, "history.html", view)
		return
	}
	defer rec.Close()

	now := time.Now()
	from, to, preset := parseTimeRange(q, now)
	view.FromText = formatRangeTime(from)
	view.ToText = formatRangeTime(to)
	view.Preset = preset
	for _, p := range timeRangePresets {
		view.RangeOpts = append(view.RangeOpts, rangeOption{Key: p.key, Label: p.label, Selected: p.key == preset})
	}

	// Collect per-router samples inside the window.
	routerSamples := map[string][]*i2pcontrol.Sample{}
	var routers []string
	for _, name := range rec.Routers() {
		var kept []*i2pcontrol.Sample
		for _, samp := range rec.History(name) {
			if inRange(samp.CollectedAt, from, to) {
				kept = append(kept, samp)
			}
		}
		if len(kept) > 0 {
			routerSamples[name] = kept
			routers = append(routers, name)
		}
	}
	sort.Strings(routers)
	view.Routers = len(routers)

	// Network aggregates inside the window.
	var net []*NetworkTotals
	for _, n := range rec.NetworkHistory() {
		if inRange(n.CollectedAt, from, to) {
			net = append(net, n)
		}
	}
	view.Charts = append(view.Charts, networkCharts(net)...)
	for _, name := range routers {
		view.Charts = append(view.Charts, routerChartsFor(name, routerSamples[name])...)
	}
	view.Samples = len(net)
	for _, kept := range routerSamples {
		view.Samples += len(kept)
	}

	// Events inside the window.
	var events []Event
	for _, ev := range rec.Events() {
		if inRange(ev.Time, from, to) {
			events = append(events, ev)
		}
	}
	view.Events = eventRows(events, EventLimit)
	view.HasSession = true
	s.render(w, "history.html", view)
}

// formatRangeTime renders a window bound, or "start" for the zero time.
func formatRangeTime(t time.Time) string {
	if t.IsZero() {
		return "start"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// routerChartsFor builds the per-router charts from an explicit sample list
// (the /history page's windowed view). History order is oldest first here,
// unlike the poller's newest-first ring.
func routerChartsFor(name string, samples []*i2pcontrol.Sample) []Chart {
	if len(samples) == 0 {
		return nil
	}
	n := len(samples)
	labels := make([]string, n)
	peers := make([]*float64, n)
	active := make([]*float64, n)
	tunPart := make([]*float64, n)
	bwIn := make([]*float64, n)
	bwOut := make([]*float64, n)
	for i, s := range samples {
		labels[i] = s.CollectedAt.Local().Format("15:04:05")
		peers[i] = f64p(s.KnownPeers)
		active[i] = f64p(s.ActivePeers)
		tunPart[i] = f64p(s.Participating)
		bwIn[i] = s.BWInbound1s
		bwOut[i] = s.BWOutbound1s
	}
	return []Chart{
		{
			Title:  name + " — peers",
			Labels: labels,
			Series: []Series{
				{Name: "known", Color: colorFor(0), Values: peers},
				{Name: "active", Color: colorFor(1), Values: active},
			},
			FormatValue: formatCount,
		},
		{
			Title:  name + " — tunnels participating",
			Labels: labels,
			Series: []Series{
				{Name: "participating", Color: colorFor(2), Values: tunPart},
			},
			FormatValue: formatCount,
		},
		{
			Title:  name + " — bandwidth",
			Labels: labels,
			Series: []Series{
				{Name: "in 1s", Color: colorFor(0), Values: bwIn},
				{Name: "out 1s", Color: colorFor(1), Values: bwOut},
			},
			FormatValue: formatBytesPerSecValue,
		},
	}
}

// render executes a template with the shared head/nav.
func (s *Server) render(w http.ResponseWriter, name string, view interface{}) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	s.pages.ExecuteTemplate(w, name, view)
}

// handleHistoryCSV exports one recorded series as CSV. scope is "network"
// or a router name; the same time-range parameters as /history apply.
func (s *Server) handleHistoryCSV(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/history.csv" {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	id := q.Get("session")
	if id == "" || !safeSessionID(id) {
		http.Error(w, "session parameter required", http.StatusBadRequest)
		return
	}
	rec, err := OpenSessionReader(s.cfg.SessionDir, id)
	if err != nil {
		http.Error(w, "cannot read session: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer rec.Close()

	now := time.Now()
	from, to, _ := parseTimeRange(q, now)
	scope := q.Get("router")

	// Validate the router scope BEFORE writing any header: scope is echoed
	// into Content-Disposition, and an unvalidated value (quotes, newlines,
	// arbitrary length) would reach the response header malformed.
	if scope != "" && scope != "network" && !safeSessionID(scope) {
		http.Error(w, "bad router name", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+id+"-"+scope+".csv\"")
	cw := csv.NewWriter(w)
	defer cw.Flush()

	if scope == "" || scope == "network" {
		cw.Write([]string{
			"collected_at", "routers", "up", "known_peers", "active_peers",
			"tunnels_inbound", "tunnels_outbound", "tunnels_participating", "bw_inbound_1s", "bw_outbound_1s",
		})
		for _, n := range rec.NetworkHistory() {
			if !inRange(n.CollectedAt, from, to) {
				continue
			}
			cw.Write([]string{
				n.CollectedAt.UTC().Format(time.RFC3339),
				strconv.Itoa(n.Routers), strconv.Itoa(n.Up),
				csvNum(n.KnownPeers), csvNum(n.ActivePeers),
				csvNum(n.TunnelsInbound), csvNum(n.TunnelsOutbound), csvNum(n.TunnelsParticip),
				csvFloat(n.BWInbound1s), csvFloat(n.BWOutbound1s),
			})
		}
		return
	}
	// scope was already validated above, before the header was written.
	cw.Write([]string{
		"collected_at", "uptime_ms", "version", "status", "net_status",
		"tunnels_inbound", "tunnels_outbound", "tunnels_participating",
		"bw_inbound_1s", "bw_outbound_1s", "known_peers", "active_peers",
	})
	for _, samp := range rec.History(scope) {
		if !inRange(samp.CollectedAt, from, to) {
			continue
		}
		cw.Write([]string{
			samp.CollectedAt.UTC().Format(time.RFC3339),
			csvNum(samp.UptimeMs), samp.Version, samp.Status, samp.NetStatusName,
			csvNum(samp.TunnelsInbound), csvNum(samp.TunnelsOutbound), csvNum(samp.Participating),
			csvFloat(samp.BWInbound1s), csvFloat(samp.BWOutbound1s),
			csvNum(samp.KnownPeers), csvNum(samp.ActivePeers),
		})
	}
}

// csvNum renders an optional integer for CSV; empty means "not reported".
func csvNum(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

// csvFloat renders an optional float for CSV; empty means "not reported".
func csvFloat(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(*v, 'f', 1, 64)
}

// handleAPIHistory serves the recorded session data as JSON:
// /api/history lists sessions; /api/history?session=<id> returns that
// session's samples, network aggregates and events, optionally filtered by
// the same from/to/range parameters as /history.
func (s *Server) handleAPIHistory(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/history" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	q := r.URL.Query()
	id := q.Get("session")
	if id == "" {
		enc.Encode(map[string]interface{}{"sessions": ListSessions(s.cfg.SessionDir)})
		return
	}
	if !safeSessionID(id) {
		w.WriteHeader(http.StatusBadRequest)
		enc.Encode(map[string]string{"error": "bad session id"})
		return
	}
	rec, err := OpenSessionReader(s.cfg.SessionDir, id)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		enc.Encode(map[string]string{"error": "cannot read session: " + err.Error()})
		return
	}
	defer rec.Close()

	now := time.Now()
	from, to, _ := parseTimeRange(q, now)
	resp := map[string]interface{}{"session": id}
	routers := map[string][]*i2pcontrol.Sample{}
	for _, name := range rec.Routers() {
		var kept []*i2pcontrol.Sample
		for _, samp := range rec.History(name) {
			if inRange(samp.CollectedAt, from, to) {
				kept = append(kept, samp)
			}
		}
		if len(kept) > 0 {
			routers[name] = kept
		}
	}
	var net []*NetworkTotals
	for _, n := range rec.NetworkHistory() {
		if inRange(n.CollectedAt, from, to) {
			net = append(net, n)
		}
	}
	var events []Event
	for _, ev := range rec.Events() {
		if inRange(ev.Time, from, to) {
			events = append(events, ev)
		}
	}
	resp["routers"] = routers
	resp["network"] = net
	resp["events"] = events
	enc.Encode(resp)
}
