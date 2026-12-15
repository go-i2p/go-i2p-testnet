package web

// Phase 3 coverage: session comparison (/compare, /api/compare).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func recordCompareSession(t *testing.T, dir, id string, base time.Time, peerBase int64) {
	t.Helper()
	rec, err := OpenSessionRecorder(dir, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		peers := peerBase + int64(i)
		rec.RecordNetwork(&NetworkTotals{CollectedAt: at, Routers: 1, Up: 1, KnownPeers: &peers})
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestComparePageRendersTwoSessions(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-20 * time.Minute)
	recordCompareSession(t, dir, "old", base, 10)
	recordCompareSession(t, dir, "new", base.Add(10*time.Minute), 20)

	s, err := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second, SessionDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/compare?a=old&b=new", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/compare = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"old", "new", "Δ mean", "known peers", "svg"} {
		if !strings.Contains(body, want) {
			t.Errorf("/compare missing %q", want)
		}
	}
}

func TestComparePageNeedsTwoSessions(t *testing.T) {
	dir := t.TempDir()
	recordCompareSession(t, dir, "only", time.Now().Add(-time.Minute), 1)

	s, _ := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second, SessionDir: dir})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/compare", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/compare = %d", rec.Code)
	}
	// With one session recorded the page must explain, not error.
	if !strings.Contains(rec.Body.String(), "pick two") {
		t.Errorf("/compare with one session should explain:\n%s", rec.Body.String()[:min(300, len(rec.Body.String()))])
	}
}

func TestAPICompareStats(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-20 * time.Minute)
	recordCompareSession(t, dir, "old", base, 10) // peers 10..14, mean 12
	recordCompareSession(t, dir, "new", base, 20) // peers 20..24, mean 22

	s, _ := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second, SessionDir: dir})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/compare?a=old&b=new", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/compare = %d", rec.Code)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	stats, ok := resp["stats"].(map[string]interface{})["known_peers"].(map[string]interface{})
	if !ok {
		t.Fatalf("no known_peers stats: %v", resp)
	}
	delta, ok := stats["delta_mean"].(float64)
	if !ok || delta < 9.9 || delta > 10.1 {
		t.Errorf("delta_mean = %v, want ~10", stats["delta_mean"])
	}
}

func TestAPICompareListsSessions(t *testing.T) {
	dir := t.TempDir()
	recordCompareSession(t, dir, "s1", time.Now().Add(-time.Minute), 1)
	s, _ := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second, SessionDir: dir})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/compare", nil))
	var resp map[string][]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp["sessions"]) != 1 || resp["sessions"][0] != "s1" {
		t.Errorf("sessions = %v", resp["sessions"])
	}
}

func TestCompareRejectsBadSessionID(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second, SessionDir: dir})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/compare?a=../etc&b=x", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad session id = %d, want 400", rec.Code)
	}
}
