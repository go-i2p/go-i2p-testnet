package main

// tunnelService refreshes the per-tunnel table on its own cadence, the same
// pattern as dashboard.TopologyService: the /tunnels page renders whatever
// the last completed refresh produced instead of blocking on container execs.

import (
	"context"
	"sync"
	"time"

	"go-i2p-testnet/lib/monitor/dashboard"
	"go-i2p-testnet/lib/monitor/web"

	"github.com/docker/docker/client"
)

// tunnelRefresh is how often the tunnel table is rebuilt. Slower than the
// metrics poll on purpose: tunnel membership changes far less often than
// counters do, and each rebuild costs one container exec per i2pd router.
const tunnelRefresh = 15 * time.Second

// tunnelCollectionTimeout bounds one rebuild so a wedged container cannot
// stall the refresher.
const tunnelCollectionTimeout = 8 * time.Second

type tunnelService struct {
	collector *dashboard.Collector
	poller    *web.Poller

	mu      sync.RWMutex
	rows    []web.TunnelRow
	at      time.Time
	cancel  context.CancelFunc
	done    chan struct{}
	running bool
}

func newTunnelService(cli *client.Client, poller *web.Poller) *tunnelService {
	return &tunnelService{
		collector: dashboard.NewCollector(cli),
		poller:    poller,
	}
}

// Start launches the refresh loop; the first refresh runs synchronously so
// the first page load has something to show.
func (t *tunnelService) Start(ctx context.Context) {
	t.mu.Lock()
	if t.running {
		t.mu.Unlock()
		return
	}
	t.running = true
	t.done = make(chan struct{})
	runCtx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	t.mu.Unlock()

	t.refresh(runCtx)
	go t.loop(runCtx, t.done)
}

func (t *tunnelService) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(tunnelRefresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.refresh(ctx)
		}
	}
}

// Stop halts the refresher and waits for it to exit.
func (t *tunnelService) Stop() {
	t.mu.Lock()
	running, cancel, doneCh := t.running, t.cancel, t.done
	t.running = false
	t.mu.Unlock()
	if !running {
		return
	}
	cancel()
	<-doneCh
}

func (t *tunnelService) refresh(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, tunnelCollectionTimeout)
	defer cancel()

	var rows []web.TunnelRow
	for _, st := range t.poller.Snapshot() {
		rows = append(rows, t.collector.WebconsoleTunnelRows(cctx, st)...)
	}

	t.mu.Lock()
	t.rows = rows
	t.at = time.Now()
	t.mu.Unlock()
}

// Rows returns the cached tunnel table and when it was collected.
func (t *tunnelService) Rows() ([]web.TunnelRow, time.Time) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := append([]web.TunnelRow(nil), t.rows...)
	return out, t.at
}
