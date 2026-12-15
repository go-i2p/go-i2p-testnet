package web

// Phase 2 coverage: JSONL session recording, load-on-start, the /history
// time-travel page, the time-range selector, and CSV export.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go-i2p-testnet/lib/monitor/i2pcontrol"
	"go-i2p-testnet/lib/monitor/topology"
)

func TestRecorderRoundTrip(t *testing.T) {
	dir := t.TempDir()
	rec, err := OpenSessionRecorder(dir, "test-session", map[string]string{"k": "v"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	s := &i2pcontrol.Sample{CollectedAt: now, KnownPeers: ptr(7)}
	rec.RecordSample("router-i2pd-1", "i2pd", s)
	rec.RecordNetwork(&NetworkTotals{CollectedAt: now, Routers: 1, Up: 1, KnownPeers: ptr(7)})
	ev := Event{Time: now, Router: "router-i2pd-1", Level: "error", Category: "tunnel", Message: "boom"}
	rec.RecordEvents([]Event{ev})
	rec.RecordTopology(&topology.Graph{GeneratedAt: now, Source: "test"})
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	// The file must exist and contain one line per record plus the meta.
	data, err := os.ReadFile(filepath.Join(dir, "test-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 5 { // meta + sample + network + event + topology
		t.Fatalf("lines = %d, want 5:\n%s", len(lines), data)
	}
	// No password-like fields leak into the file.
	if strings.Contains(string(data), "password") {
		t.Error("session file must not contain the word 'password'")
	}

	// Reopen: everything must load back.
	rec2, err := OpenSessionRecorder(dir, "test-session", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rec2.Close()
	got := rec2.History("router-i2pd-1")
	if len(got) != 1 || got[0].KnownPeers == nil || *got[0].KnownPeers != 7 {
		t.Fatalf("history not loaded: %+v", got)
	}
	if len(rec2.NetworkHistory()) != 1 {
		t.Errorf("network history not loaded: %+v", rec2.NetworkHistory())
	}
	if evs := rec2.Events(); len(evs) != 1 || evs[0].Message != "boom" {
		t.Errorf("events not loaded: %+v", evs)
	}
	if g := rec2.Topology(); g == nil || g.Source != "test" {
		t.Errorf("topology not loaded: %+v", g)
	}
}

func TestRecorderSkipsCorruptLines(t *testing.T) {
	dir := t.TempDir()
	// A torn trailing line (crash mid-write) must not break the load.
	content := `{"kind":"sample","at":"2026-01-02T15:00:00Z","router":"r1","impl":"i2pd","sample":{"collected_at":"2026-01-02T15:00:00Z","known_peers":3}}
{"kind":"sample","at":"2026-01-02T15:00:05Z","router":"r1","sample":{"collected_at":"2026-01-02T15:00:05Z",`
	if err := os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := OpenSessionRecorder(dir, "s", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	got := rec.History("r1")
	if len(got) != 1 {
		t.Fatalf("corrupt line must be skipped, got %d samples", len(got))
	}
}

func TestRecorderEventsNotDuplicatedOnReopen(t *testing.T) {
	dir := t.TempDir()
	rec, _ := OpenSessionRecorder(dir, "s", nil)
	now := time.Now()
	rec.RecordEvents([]Event{{Time: now, Router: "r", Level: "error", Category: "tunnel", Message: "x"}})
	rec.Close()

	rec2, _ := OpenSessionRecorder(dir, "s", nil)
	defer rec2.Close()
	// Re-recording the same event must be a no-op (lastEventAt guard).
	rec2.RecordEvents([]Event{{Time: now, Router: "r", Level: "error", Category: "tunnel", Message: "x"}})
	rec2.Close()

	rec3, _ := OpenSessionRecorder(dir, "s", nil)
	defer rec3.Close()
	if n := len(rec3.Events()); n != 1 {
		t.Errorf("events duplicated on reopen: %d", n)
	}
}

func TestPollerAttachRecorderLoadsHistory(t *testing.T) {
	dir := t.TempDir()
	rec, _ := OpenSessionRecorder(dir, "s", nil)
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 3; i++ {
		rec.RecordSample("router-i2pd-1", "i2pd", &i2pcontrol.Sample{
			CollectedAt: base.Add(time.Duration(i) * time.Minute),
			KnownPeers:  ptr(int64(i)),
		})
	}
	rec.Close()

	rec2, _ := OpenSessionRecorder(dir, "s", nil)
	defer rec2.Close()
	p := NewPoller(time.Second, time.Second, func(context.Context) []Target { return nil })
	p.AttachRecorder(rec2)
	st, ok := p.Get("router-i2pd-1")
	if !ok {
		t.Fatal("router not loaded from recorder")
	}
	if len(st.History) != 3 {
		t.Fatalf("history = %d, want 3", len(st.History))
	}
	// Newest first, and the latest sample is the current one.
	if st.History[0].KnownPeers == nil || *st.History[0].KnownPeers != 2 {
		t.Errorf("history not newest-first: %+v", st.History[0])
	}
}

func TestPollerRecordsSamplesToRecorder(t *testing.T) {
	r := newMockRouter(t)
	dir := t.TempDir()
	rec, _ := OpenSessionRecorder(dir, "s", nil)
	defer rec.Close()
	p := NewPoller(5*time.Millisecond, time.Second, func(context.Context) []Target {
		return []Target{{Name: "h", URL: r.srv.URL, Password: "p"}}
	})
	p.AttachRecorder(rec)
	ctx := context.Background()
	p.DispatchNow(ctx)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(rec.History("h")) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(rec.History("h")) == 0 {
		t.Fatal("sample not recorded to session file")
	}
}

func TestParseTimeRange(t *testing.T) {
	now := time.Date(2026, 1, 2, 15, 4, 5, 0, time.Local)
	q := url.Values{}
	from, to, preset := parseTimeRange(q, now)
	if !from.IsZero() || preset != "all" {
		t.Errorf("default range = %v..%v (%s), want all", from, to, preset)
	}

	q.Set("range", "1h")
	from, _, preset = parseTimeRange(q, now)
	if preset != "1h" || !from.Equal(now.Add(-time.Hour)) {
		t.Errorf("1h range = %v (%s)", from, preset)
	}

	q.Set("from", "2026-01-02 14:00")
	q.Set("to", "2026-01-02 15:00")
	from, to, preset = parseTimeRange(q, now)
	if preset != "custom" || from.Hour() != 14 || to.Hour() != 15 {
		t.Errorf("custom range = %v..%v (%s)", from, to, preset)
	}

	// Inverted bounds are swapped, not rejected.
	q.Set("from", "2026-01-02 16:00")
	q.Set("to", "2026-01-02 15:00")
	from, to, _ = parseTimeRange(q, now)
	if from.After(to) {
		t.Errorf("inverted range not normalized: %v..%v", from, to)
	}
}

func TestHistoryPageRendersRecordedSession(t *testing.T) {
	dir := t.TempDir()
	rec, _ := OpenSessionRecorder(dir, "sess-1", nil)
	base := time.Now().Add(-10 * time.Minute)
	for i := 0; i < 5; i++ {
		rec.RecordSample("router-i2pd-1", "i2pd", &i2pcontrol.Sample{
			CollectedAt: base.Add(time.Duration(i) * time.Minute),
			KnownPeers:  ptr(int64(10 + i)),
			ActivePeers: ptr(int64(i)),
		})
	}
	rec.RecordNetwork(&NetworkTotals{CollectedAt: base, Routers: 1, Up: 1, KnownPeers: ptr(10)})
	rec.Close()

	s, err := NewServer(ServerConfig{
		Poller:       staticPoller(),
		PollInterval: 5 * time.Second,
		SessionDir:   dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec2 := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/history?session=sess-1", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("/history = %d", rec2.Code)
	}
	body := rec2.Body.String()
	for _, want := range []string{"sess-1", "router-i2pd-1", "last hour", "history.csv"} {
		if !strings.Contains(body, want) {
			t.Errorf("/history missing %q", want)
		}
	}
}

func TestHistoryPageTimeRangeFilters(t *testing.T) {
	dir := t.TempDir()
	rec, _ := OpenSessionRecorder(dir, "sess-1", nil)
	now := time.Now()
	// One sample inside the last hour, one far outside it.
	rec.RecordSample("r", "i2pd", &i2pcontrol.Sample{CollectedAt: now.Add(-time.Minute), KnownPeers: ptr(1)})
	rec.RecordSample("r", "i2pd", &i2pcontrol.Sample{CollectedAt: now.Add(-48 * time.Hour), KnownPeers: ptr(2)})
	rec.Close()

	s, _ := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second, SessionDir: dir})
	rec1 := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/history?session=sess-1&range=1h", nil))
	// The sample-count line is the honest check: only the in-range sample
	// may be counted.
	if !strings.Contains(rec1.Body.String(), "· 1 samples") {
		body := rec1.Body.String()
		t.Errorf("range filter did not drop the old sample:\n%s", body[:min(400, len(body))])
	}
}

func TestHistoryCSVExport(t *testing.T) {
	dir := t.TempDir()
	rec, _ := OpenSessionRecorder(dir, "sess-1", nil)
	now := time.Now()
	rec.RecordSample("router-i2pd-1", "i2pd", &i2pcontrol.Sample{
		CollectedAt: now, KnownPeers: ptr(42), ActivePeers: ptr(3),
	})
	rec.RecordNetwork(&NetworkTotals{CollectedAt: now, Routers: 1, Up: 1, KnownPeers: ptr(42)})
	rec.Close()

	s, _ := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second, SessionDir: dir})
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/history.csv?session=sess-1", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("/history.csv = %d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "text/csv" {
		t.Errorf("content type = %q", ct)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "known_peers") || !strings.Contains(body, "42") {
		t.Errorf("CSV missing data:\n%s", body)
	}

	// Per-router export.
	rr2 := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/history.csv?session=sess-1&router=router-i2pd-1", nil))
	if !strings.Contains(rr2.Body.String(), "42") {
		t.Errorf("per-router CSV missing data:\n%s", rr2.Body.String())
	}
}

func TestHistoryRequiresSessionDir(t *testing.T) {
	s, _ := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second})
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/history", nil))
	if rr.Code != http.StatusNotFound {
		t.Errorf("/history without SessionDir = %d, want 404", rr.Code)
	}
}

func TestSafeSessionID(t *testing.T) {
	for _, ok := range []string{"20260102-150405", "my_session-1", "abc"} {
		if !SafeSessionID(ok) {
			t.Errorf("%q should be safe", ok)
		}
	}
	for _, bad := range []string{"", "../etc", "a/b", "a b", strings.Repeat("x", 65)} {
		if SafeSessionID(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestListSessionsNewestFirst(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"20260101-000000", "20260102-000000", "20251231-000000"} {
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := ListSessions(dir)
	if len(got) != 3 || got[0] != "20260102-000000" || got[2] != "20251231-000000" {
		t.Errorf("ListSessions = %v", got)
	}
}

func TestSessionRecordJSONShape(t *testing.T) {
	// The JSONL contract: kind/at discriminate, payloads are nested.
	rec := SessionRecord{Kind: "sample", At: time.Now(), Router: "r", Sample: &i2pcontrol.Sample{}}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"kind":"sample"`) {
		t.Errorf("record shape changed: %s", b)
	}
}

func TestAPIHistory(t *testing.T) {
	dir := t.TempDir()
	rec, _ := OpenSessionRecorder(dir, "sess-1", nil)
	now := time.Now()
	rec.RecordSample("router-i2pd-1", "i2pd", &i2pcontrol.Sample{CollectedAt: now, KnownPeers: ptr(9)})
	rec.Close()

	s, _ := NewServer(ServerConfig{Poller: staticPoller(), PollInterval: 5 * time.Second, SessionDir: dir})

	// Listing.
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "sess-1") {
		t.Fatalf("list = %d %s", rr.Code, rr.Body.String())
	}

	// One session.
	rr2 := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/history?session=sess-1", nil))
	if rr2.Code != http.StatusOK {
		t.Fatalf("session = %d", rr2.Code)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rr2.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	routers, ok := resp["routers"].(map[string]interface{})
	if !ok || routers["router-i2pd-1"] == nil {
		t.Errorf("routers missing from response: %v", resp)
	}

	// Bad session id is rejected, not fatal.
	rr3 := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr3, httptest.NewRequest(http.MethodGet, "/api/history?session=../etc", nil))
	if rr3.Code != http.StatusBadRequest {
		t.Errorf("bad id = %d, want 400", rr3.Code)
	}
}
