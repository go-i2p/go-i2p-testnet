package web

// Phase 2: session persistence. The poller keeps HistorySamples samples in
// memory (~5 minutes at the default interval); this file appends every
// sample, network aggregate, event and topology snapshot to an append-only
// JSONL file under logs/sessions/ so the dashboard survives restarts and the
// charts can answer "what happened over the last hour".
//
// Design constraints from the roadmap:
//
//   - JSONL + in-memory ring only — no SQLite, no external services.
//   - Append-only: a crash mid-write leaves one corrupt trailing line at
//     worst, and the loader skips unparseable lines instead of failing.
//   - No secrets: samples carry only I2PControl counters; the I2PControl
//     password never reaches a Target's serialized form.

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go-i2p-testnet/lib/monitor/i2pcontrol"
	"go-i2p-testnet/lib/monitor/topology"
)

// SessionDir is where recorded sessions live, relative to the working
// directory (the same place the captured router logs live).
const SessionDir = "logs/sessions"

// SessionMeta is the run metadata recorded once per session: what was
// running, so a FINDINGS.md-style report can cite it without re-deriving it.
type SessionMeta struct {
	ID        string            `json:"id"`
	StartedAt time.Time         `json:"started_at"`
	Notes     map[string]string `json:"notes,omitempty"`
}

// SessionRecord is one JSONL line. Exactly one of the payload fields is set
// per record; the Kind field discriminates.
type SessionRecord struct {
	Kind     string             `json:"kind"` // meta | sample | network | event | topology
	At       time.Time          `json:"at"`
	Router   string             `json:"router,omitempty"`
	Impl     string             `json:"impl,omitempty"`
	Sample   *i2pcontrol.Sample `json:"sample,omitempty"`
	Network  *NetworkTotals     `json:"network,omitempty"`
	Event    *Event             `json:"event,omitempty"`
	Topology *topology.Graph    `json:"topology,omitempty"`
}

// Recorder appends session records to a JSONL file and keeps the loaded
// history in memory so the dashboard can serve it after a restart.
type Recorder struct {
	mu   sync.Mutex
	path string
	f    *os.File
	enc  *json.Encoder

	// In-memory ring of loaded + recorded data, oldest first.
	samples map[string][]*i2pcontrol.Sample // router name -> oldest first
	network []*NetworkTotals
	events  []Event
	topo    *topology.Graph
	meta    *SessionMeta

	// lastEventAt suppresses re-recording events already in the file.
	lastEventAt time.Time

	// readOnly is set by OpenSessionReader: the file is opened for reading
	// only, no meta record is written, and the Record* methods are no-ops.
	readOnly bool
}

// OpenSessionRecorder opens (creating if needed) the session file for the
// given session ID under dir, loads any existing records back into memory,
// and writes a fresh meta record. dir is typically SessionDir.
func OpenSessionRecorder(dir, sessionID string, meta map[string]string) (*Recorder, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, sessionID+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	r := &Recorder{
		path:    path,
		f:       f,
		enc:     json.NewEncoder(f),
		samples: map[string][]*i2pcontrol.Sample{},
	}
	r.load()
	r.meta = &SessionMeta{ID: sessionID, StartedAt: time.Now(), Notes: meta}
	// Best-effort: a failed meta write must not kill the dashboard.
	_ = r.write(SessionRecord{Kind: "meta", At: r.meta.StartedAt})
	return r, nil
}

// OpenSessionReader opens an existing session file for reading only: it never
// creates the file, never writes a meta record, and its Record* methods are
// no-ops. The read-only dashboard pages (/history, /compare, /api/*) use this
// so that GET requests do not mutate or grow the session file, and a probe of
// a nonexistent session id does not litter SessionDir with empty files.
func OpenSessionReader(dir, sessionID string) (*Recorder, error) {
	path := filepath.Join(dir, sessionID+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	r := &Recorder{
		path:     path,
		f:        f,
		samples:  map[string][]*i2pcontrol.Sample{},
		readOnly: true,
	}
	r.load()
	return r, nil
}

// load replays an existing session file so a restarted CLI continues the
// same charts. Corrupt or unknown lines are skipped, never fatal.
func (r *Recorder) load() {
	f, err := os.Open(r.path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec SessionRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue // torn write from a crash: skip it
		}
		switch rec.Kind {
		case "sample":
			if rec.Sample != nil && rec.Router != "" {
				r.samples[rec.Router] = append(r.samples[rec.Router], rec.Sample)
			}
		case "network":
			if rec.Network != nil {
				r.network = append(r.network, rec.Network)
			}
		case "event":
			if rec.Event != nil {
				r.events = append(r.events, *rec.Event)
				if rec.Event.Time.After(r.lastEventAt) {
					r.lastEventAt = rec.Event.Time
				}
			}
		case "topology":
			if rec.Topology != nil {
				r.topo = rec.Topology
			}
		case "meta":
			// meta lines are informational; the newest one wins.
		}
	}
}

// write appends one record. Callers hold r.mu. A read-only recorder has no
// encoder, so writes are dropped rather than panicking.
func (r *Recorder) write(rec SessionRecord) error {
	if r.readOnly {
		return nil
	}
	return r.enc.Encode(&rec)
}

// RecordSample appends one router sample.
func (r *Recorder) RecordSample(router, impl string, s *i2pcontrol.Sample) {
	if s == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples[router] = append(r.samples[router], s)
	_ = r.write(SessionRecord{Kind: "sample", At: s.CollectedAt, Router: router, Impl: impl, Sample: s})
}

// RecordNetwork appends one network aggregate.
func (r *Recorder) RecordNetwork(n *NetworkTotals) {
	if n == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.network = append(r.network, n)
	_ = r.write(SessionRecord{Kind: "network", At: n.CollectedAt, Network: n})
}

// RecordEvents appends events newer than the last recorded one, so a
// restart does not duplicate the timeline.
func (r *Recorder) RecordEvents(events []Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ev := range events {
		if !ev.Time.After(r.lastEventAt) {
			continue
		}
		r.events = append(r.events, ev)
		r.lastEventAt = ev.Time
		_ = r.write(SessionRecord{Kind: "event", At: ev.Time, Event: &ev})
	}
}

// RecordTopology appends a topology snapshot.
func (r *Recorder) RecordTopology(g *topology.Graph) {
	if g == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.topo = g
	_ = r.write(SessionRecord{Kind: "topology", At: g.GeneratedAt, Topology: g})
}

// History returns the recorded samples for one router, oldest first.
func (r *Recorder) History(router string) []*i2pcontrol.Sample {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*i2pcontrol.Sample, len(r.samples[router]))
	copy(out, r.samples[router])
	return out
}

// NetworkHistory returns the recorded network aggregates, oldest first.
func (r *Recorder) NetworkHistory() []*NetworkTotals {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*NetworkTotals, len(r.network))
	copy(out, r.network)
	return out
}

// Events returns the recorded events, newest first.
func (r *Recorder) Events() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Event, len(r.events))
	copy(out, r.events)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out
}

// Topology returns the last recorded topology snapshot, if any.
func (r *Recorder) Topology() *topology.Graph {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.topo
}

// Meta returns the session metadata.
func (r *Recorder) Meta() *SessionMeta {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.meta
}

// Path returns the session file location.
func (r *Recorder) Path() string { return r.path }

// Routers returns the router names that have recorded samples, sorted.
func (r *Recorder) Routers() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.samples))
	for name := range r.samples {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Close flushes and closes the underlying file.
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f.Close()
}

// NewSessionID builds a sortable session identifier: 20260102-150405.
func NewSessionID(t time.Time) string {
	return t.Format("20060102-150405")
}

// ListSessions returns the recorded session IDs under dir, newest first.
func ListSessions(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(e.Name(), ".jsonl"))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	return ids
}

// SessionSummary is one line of the /sessions listing.
type SessionSummary struct {
	ID        string
	StartedAt string
	Samples   int
	Routers   int
	Events    int
}

// SummarizeSession reads a session file and returns headline counts. It is
// used by the /sessions page and the CLI; it never fails the caller.
func SummarizeSession(dir, id string) *SessionSummary {
	path := filepath.Join(dir, id+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	sum := &SessionSummary{ID: id}
	routers := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec SessionRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		switch rec.Kind {
		case "meta":
			sum.StartedAt = rec.At.Local().Format("2006-01-02 15:04:05")
		case "sample":
			sum.Samples++
			if rec.Router != "" {
				routers[rec.Router] = true
			}
		case "event":
			sum.Events++
		}
	}
	sum.Routers = len(routers)
	return sum
}

// sessionIDShape guards against path traversal in user-supplied session IDs.
var sessionIDShape = func() func(string) bool {
	return func(s string) bool {
		if s == "" || len(s) > 64 {
			return false
		}
		for _, r := range s {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return false
			}
		}
		return true
	}
}()

// safeSessionID reports whether id can be used as a file name.
func safeSessionID(id string) bool { return sessionIDShape(id) }

// SafeSessionID reports whether id is safe to use as a session file name
// (letters, digits, '-' and '_' only). Exported for the CLI's flag
// validation.
func SafeSessionID(id string) bool { return safeSessionID(id) }
