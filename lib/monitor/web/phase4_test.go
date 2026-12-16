package web

// Phase 4 tests: the scale & breadth additions — an opt-in force-directed
// topology layout and the active control-latency probe surfaced in the views
// and the JSON API.

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-i2p-testnet/lib/monitor/i2pcontrol"
	"go-i2p-testnet/lib/monitor/topology"
)

// TestLayoutForcePlacesEveryNodeWithinCanvas: the force layout must place
// every named node, keep positions finite and inside the canvas, and be
// deterministic (identical input → identical picture) so the page is stable
// between refreshes.
func TestLayoutForcePlacesEveryNodeWithinCanvas(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e", "f"}
	edges := []topology.Edge{
		{From: "a", To: "b", Kind: topology.KindObserved},
		{From: "b", To: "c", Kind: topology.KindObserved},
		{From: "c", To: "a", Kind: topology.KindInferred},
		{From: "d", To: "e", Kind: topology.KindObserved},
		{From: "e", To: "f", Kind: topology.KindInferred},
	}
	place := func() []topologyRing {
		rings, w, h, _ := layoutForce(names, edges)
		if len(rings) != len(names) {
			t.Fatalf("placed %d nodes, want %d", len(rings), len(names))
		}
		for _, r := range rings {
			if math.IsNaN(r.X) || math.IsNaN(r.Y) || math.IsInf(r.X, 0) || math.IsInf(r.Y, 0) {
				t.Fatalf("node %s has non-finite position (%v,%v)", r.Name, r.X, r.Y)
			}
			if r.X < 0 || r.X > w || r.Y < 0 || r.Y > h {
				t.Errorf("node %s at (%.1f,%.1f) outside canvas %.0fx%.0f", r.Name, r.X, r.Y, w, h)
			}
		}
		return rings
	}
	first := place()
	second := place()
	for i := range first {
		if first[i].Name != second[i].Name || first[i].X != second[i].X || first[i].Y != second[i].Y {
			t.Fatalf("force layout is not deterministic at node %d: %+v vs %+v", i, first[i], second[i])
		}
	}
}

// TestLayoutForceClustersConnected: connected nodes must end up closer than
// disconnected ones — the whole point of a force layout over the ring.
func TestLayoutForceClustersConnected(t *testing.T) {
	names := []string{"a", "b", "c", "d"}
	edges := []topology.Edge{
		{From: "a", To: "b", Kind: topology.KindObserved},
		{From: "c", To: "d", Kind: topology.KindObserved},
	}
	rings, _, _, _ := layoutForce(names, edges)
	pos := map[string][2]float64{}
	for _, r := range rings {
		pos[r.Name] = [2]float64{r.X, r.Y}
	}
	dist := func(x, y string) float64 {
		dx, dy := pos[x][0]-pos[y][0], pos[x][1]-pos[y][1]
		return math.Hypot(dx, dy)
	}
	linked := dist("a", "b")
	unlinked := dist("a", "c")
	if linked >= unlinked {
		t.Errorf("connected a-b (%.1f) should be closer than unconnected a-c (%.1f)", linked, unlinked)
	}
}

// TestForceLayoutRouteRenders: with ForceLayout enabled the topology page must
// still render a valid SVG with every node placed.
func TestForceLayoutRouteRenders(t *testing.T) {
	s, err := NewServer(ServerConfig{
		Poller:       staticPoller(),
		PollInterval: 5 * time.Second,
		Topology:     func(context.Context) *topology.Graph { return graphFixture() },
		ForceLayout:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/topology", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/topology = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<svg") {
		t.Error("force layout produced no SVG")
	}
	for _, want := range []string{"router-i2pd-1", "router-i2pd-2"} {
		if !strings.Contains(body, want) {
			t.Errorf("force layout missing node %q", want)
		}
	}
}

// TestLatencySurfacedInViewsAndAPI: the measured probe round-trip must reach
// the index table, the router detail page and the JSON API.
func TestLatencySurfacedInViewsAndAPI(t *testing.T) {
	rtt := 42.0
	st := &RouterStatus{
		Name: "router-i2pd-1", Impl: "i2pd", State: StateUp,
		LastSeen: time.Now(),
		Sample:   &i2pcontrol.Sample{CollectedAt: time.Now(), LatencyMs: &rtt},
	}
	p := staticPoller(st)
	s, err := NewServer(ServerConfig{Poller: p, PollInterval: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), "42 ms") {
		t.Errorf("index page missing latency value: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/router/router-i2pd-1", nil))
	if !strings.Contains(rec.Body.String(), "42 ms") {
		t.Errorf("router page missing latency value")
	}

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var resp apiStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Routers) != 1 || resp.Routers[0].Sample == nil {
		t.Fatalf("api status shape unexpected: %+v", resp.Routers)
	}
	if resp.Routers[0].Sample.LatencyMs == nil || *resp.Routers[0].Sample.LatencyMs != 42 {
		t.Errorf("api latency = %v, want 42", resp.Routers[0].Sample.LatencyMs)
	}
}
