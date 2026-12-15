package web

// Phase 1 views: the data the dashboard already collects but did not show —
// per-tunnel rows from i2pd's webconsole, the raw transport-session table
// behind the topology graph's observed edges, and a structured event stream
// parsed from the router logs the testnet captures.

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

// itoa formats a port for display.
func itoa(v int) string { return strconv.Itoa(v) }

// EventLimit is how many events the timeline shows per page.
const EventLimit = 50

type tunnelsView struct {
	Title       string
	NavNote     string
	RefreshSecs int
	Generated   string
	Age         string
	Rows        []TunnelRow
	Inbound     int
	Outbound    int
	Failed      int
}

func (s *Server) handleTunnels(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/tunnels" {
		http.NotFound(w, r)
		return
	}
	if s.cfg.Tunnels == nil {
		http.NotFound(w, r)
		return
	}
	rows, at := s.cfg.Tunnels()
	view := tunnelsView{
		Title:       "tunnels",
		NavNote:     "per-tunnel detail from i2pd webconsole",
		RefreshSecs: int(s.cfg.PollInterval / time.Second),
		Rows:        rows,
	}
	if !at.IsZero() {
		view.Generated = formatClockFull(at)
		view.Age = formatAgo(at)
	} else {
		view.Generated = "never"
		view.Age = "never"
	}
	for _, row := range rows {
		switch row.Direction {
		case "inbound":
			view.Inbound++
		case "outbound":
			view.Outbound++
		}
		if row.Status == "failed" {
			view.Failed++
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	s.pages.ExecuteTemplate(w, "tunnels.html", view)
}

func (s *Server) handleAPITunnels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if s.cfg.Tunnels == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		enc.Encode(map[string]string{"error": "tunnel collection is not configured"})
		return
	}
	rows, at := s.cfg.Tunnels()
	resp := map[string]interface{}{"tunnels": rows}
	if !at.IsZero() {
		resp["collected_at"] = at.UTC().Format(time.RFC3339)
	}
	enc.Encode(resp)
}

type transportsView struct {
	Title       string
	NavNote     string
	RefreshSecs int
	Generated   string
	Age         string
	Rows        []transportRow
	SSU2        int
	NTCP2       int
	Other       int
}

type transportRow struct {
	Router    string
	Transport string
	Peer      string
	Hash      string
	Sent      string
	Recv      string
}

func (s *Server) handleTransports(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/transports" {
		http.NotFound(w, r)
		return
	}
	if s.cfg.Sessions == nil {
		http.NotFound(w, r)
		return
	}
	sessions, at := s.cfg.Sessions()
	view := transportsView{
		Title:       "transports",
		NavNote:     "transport sessions from router webconsoles",
		RefreshSecs: int(s.cfg.PollInterval / time.Second),
	}
	if !at.IsZero() {
		view.Generated = formatClockFull(at)
		view.Age = formatAgo(at)
	} else {
		view.Generated = "never"
		view.Age = "never"
	}
	for _, sess := range sessions {
		row := transportRow{
			Router:    sess.From,
			Transport: sess.Transport,
			Peer:      sess.PeerIP,
			Hash:      shortHash(sess.HashPrefix),
			Sent:      humanBytes(sess.BytesSent),
			Recv:      humanBytes(sess.BytesReceived),
		}
		if sess.PeerPort != 0 {
			row.Peer = row.Peer + ":" + itoa(sess.PeerPort)
		}
		switch sess.Transport {
		case "SSU2":
			view.SSU2++
		case "NTCP2":
			view.NTCP2++
		default:
			view.Other++
		}
		view.Rows = append(view.Rows, row)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	s.pages.ExecuteTemplate(w, "transports.html", view)
}

func (s *Server) handleAPITransports(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if s.cfg.Sessions == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		enc.Encode(map[string]string{"error": "session collection is not configured"})
		return
	}
	sessions, at := s.cfg.Sessions()
	resp := map[string]interface{}{"sessions": sessions}
	if !at.IsZero() {
		resp["collected_at"] = at.UTC().Format(time.RFC3339)
	}
	enc.Encode(resp)
}

// eventTimeline renders the shared event list for a page scope. router, when
// non-empty, filters to that router.
func (s *Server) eventTimeline(router string) []EventRow {
	if s.cfg.Events == nil {
		return nil
	}
	events := s.cfg.Events()
	if router != "" {
		events = eventsFor(events, router)
	}
	return eventRows(events, EventLimit)
}
