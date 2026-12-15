package web

// Phase 1 coverage: the event-stream parser, the /tunnels and /transports
// views, and the event timeline on / and per-router pages.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go-i2p-testnet/lib/monitor/topology"
)

func TestParseLogLineI2PD(t *testing.T) {
	line := "2026-12-15T05:34:11.378436732Z 05:34:11@756/error - Tunnels: Can't create outbound tunnel, no peers available"
	ev, ok := ParseLogLine("router-i2pd-1", line)
	if !ok {
		t.Fatal("i2pd error line must parse")
	}
	if ev.Level != "error" || ev.Category != "tunnel" || ev.Router != "router-i2pd-1" {
		t.Errorf("got %+v", ev)
	}
	if !strings.Contains(ev.Message, "Can't create outbound tunnel") {
		t.Errorf("message = %q", ev.Message)
	}
	if ev.Time.Year() != 2026 {
		t.Errorf("timestamp not parsed: %v", ev.Time)
	}
}

func TestParseLogLineGoI2P(t *testing.T) {
	line := "2026-12-15T05:36:13.852141884Z time=2026-12-15 05:36:13 level=error msg=all NAT traversal protocols failed error=boom"
	ev, ok := ParseLogLine("router-goi2p-10", line)
	if !ok {
		t.Fatal("go-i2p error line must parse")
	}
	if ev.Level != "error" {
		t.Errorf("level = %q", ev.Level)
	}
	if !strings.Contains(ev.Message, "NAT traversal") {
		t.Errorf("message = %q", ev.Message)
	}
}

func TestParseLogLineFiltersNoise(t *testing.T) {
	cases := []string{
		"",
		"not a timestamp line",
		// An info line with no tunnel/session/lifecycle signal must be
		// dropped so the timeline stays readable.
		"2026-12-15T05:34:04.372694015Z 05:34:04@299/info - Log: Logging level set to info",
	}
	for _, in := range cases {
		if _, ok := ParseLogLine("r", in); ok {
			t.Errorf("ParseLogLine(%q) should be filtered", in)
		}
	}
	// A signal-bearing info line must survive.
	line := "2026-12-15T05:34:04.375492144Z 05:34:04@299/info - Daemon: Starting Tunnels"
	if _, ok := ParseLogLine("r", line); !ok {
		t.Error("lifecycle info line must be kept")
	}
}

func TestReadEventsReadsLogDir(t *testing.T) {
	dir := t.TempDir()
	content := strings.Join([]string{
		"2026-12-15T05:34:04.280455128Z 05:34:04@299/none - i2pd v2.56.0 starting...",
		"2026-12-15T05:34:11.378436732Z 05:34:11@756/error - Tunnels: Can't create outbound tunnel, no peers available",
		"2026-12-15T05:35:00.000000000Z 05:35:00@756/info - Tunnels: some noise",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "router-i2pd-1.log"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// Files that are not router logs must be ignored.
	if err := os.WriteFile(filepath.Join(dir, "other.log"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	events := ReadEvents(dir, 50)
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3: %+v", len(events), events)
	}
	// Newest first.
	if !events[0].Time.After(events[1].Time) {
		t.Errorf("events not newest-first: %+v", events)
	}
	if events[0].Category != "tunnel" {
		t.Errorf("newest event should be the tunnel failure, got %+v", events[0])
	}
}

func TestTunnelsPageRendersRows(t *testing.T) {
	p := staticPoller()
	rows := []TunnelRow{
		{Router: "router-i2pd-1", Direction: "inbound", Hash: "abc", Status: "established", Bytes: "1.2 KiB"},
		{Router: "router-i2pd-1", Direction: "outbound", Hash: "def", Status: "failed", Bytes: "0 B"},
	}
	s, err := NewServer(ServerConfig{
		Poller: p, PollInterval: 5 * time.Second,
		Tunnels: func() ([]TunnelRow, time.Time) { return rows, time.Now() },
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tunnels", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/tunnels = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"router-i2pd-1", "inbound", "outbound", "established", "failed", "1.2 KiB"} {
		if !strings.Contains(body, want) {
			t.Errorf("/tunnels missing %q", want)
		}
	}
}

func TestTransportsPageRendersSessions(t *testing.T) {
	p := staticPoller()
	sessions := []topology.Session{
		{From: "router-i2pd-1", PeerIP: "172.28.0.3", PeerPort: 4567, HashPrefix: "T2gE", Transport: "SSU2", BytesSent: 1024, BytesReceived: 2048},
	}
	s, err := NewServer(ServerConfig{
		Poller: p, PollInterval: 5 * time.Second,
		Sessions: func() ([]topology.Session, time.Time) { return sessions, time.Now() },
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/transports", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/transports = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"router-i2pd-1", "SSU2", "172.28.0.3:4567", "T2gE"} {
		if !strings.Contains(body, want) {
			t.Errorf("/transports missing %q", want)
		}
	}
}

func TestEventTimelineOnIndexAndRouter(t *testing.T) {
	now := time.Now()
	events := []Event{
		{Time: now, Router: "r1", Level: "error", Category: "tunnel", Message: "Can't create outbound tunnel"},
		{Time: now.Add(-time.Second), Router: "r2", Level: "warn", Category: "transport", Message: "SSU2: session terminated"},
	}
	st := &RouterStatus{Name: "r1", Impl: "i2pd", State: StateUp, Sample: sample(), LastSeen: now}
	s, err := NewServer(ServerConfig{
		Poller: staticPoller(st), PollInterval: 5 * time.Second,
		Events: func() []Event { return events },
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "Event timeline") || !strings.Contains(body, "Can&#39;t create outbound tunnel") {
		t.Error("index must show the event timeline")
	}

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/router/r1", nil))
	body = rec.Body.String()
	if !strings.Contains(body, "Can&#39;t create outbound tunnel") {
		t.Error("router page must show its own events")
	}
	if strings.Contains(body, "SSU2: session terminated") {
		t.Error("router page must not show other routers' events")
	}
}

func TestNewPagesAbsentWithoutConfig(t *testing.T) {
	s := newTestServer(t, staticPoller())
	for _, path := range []string{"/tunnels", "/transports"} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404 when the collector is not configured", path, rec.Code)
		}
	}
}
