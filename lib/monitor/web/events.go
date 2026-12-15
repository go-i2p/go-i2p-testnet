package web

// Structured event stream: the router logs the testnet already captures to
// logs/router-<name>.log contain the exact lines FINDINGS.md quotes by hand
// (tunnel build failures, session terminations, restarts). This file parses
// them into a timeline instead of leaving them as raw text.
//
// Two log formats are handled:
//
//	i2pd:   2026-12-15T05:34:11.378Z 05:34:11@756/error - Tunnels: Can't create outbound tunnel, ...
//	go-i2p: 2026-12-15T05:36:13.852Z time=2026-12-15 05:36:13 level=error msg=failed to create ...
//
// Both start with an RFC3339 timestamp written by Docker's log multiplexer.

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Event is one structured line from a router's log.
type Event struct {
	Time     time.Time `json:"time"`
	Router   string    `json:"router"`
	Level    string    `json:"level"`    // info | warn | error
	Category string    `json:"category"` // tunnel | transport | lifecycle | other
	Message  string    `json:"message"`
}

// maxEventFileBytes bounds how much of each log file is inspected per page
// render. The dashboard calls this while rendering, so it must stay cheap;
// the tail is what matters for a live timeline.
const maxEventFileBytes = 256 * 1024

// i2pdLineRe matches "HH:MM:SS@pid/level - message" after the Docker
// timestamp prefix.
var i2pdLineRe = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}@\d+/(\w+) - (.*)$`)

// goi2pLevelRe and goi2pMsgRe pull the structured fields go-i2p's slog
// output puts on every line.
var (
	goi2pLevelRe = regexp.MustCompile(`\blevel=(\w+)`)
	goi2pMsgRe   = regexp.MustCompile(`\bmsg=(.*)$`)
)

// ParseLogLine turns one captured log line into an Event. It returns false
// for lines that carry no signal (debug chatter, blank lines, unparsable
// prefixes) so the timeline stays readable.
func ParseLogLine(router, line string) (Event, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return Event{}, false
	}
	ts, rest, found := strings.Cut(line, " ")
	if !found {
		return Event{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return Event{}, false
	}
	ev := Event{Time: t, Router: router}

	if m := i2pdLineRe.FindStringSubmatch(rest); m != nil {
		ev.Level = normalizeLevel(m[1])
		ev.Message = strings.TrimSpace(m[2])
	} else {
		lm := goi2pLevelRe.FindString(rest)
		mm := goi2pMsgRe.FindStringSubmatch(rest)
		if lm == "" || mm == nil {
			return Event{}, false
		}
		ev.Level = normalizeLevel(strings.TrimPrefix(lm, "level="))
		ev.Message = strings.TrimSpace(mm[1])
	}
	if ev.Message == "" {
		return Event{}, false
	}
	ev.Category = categorize(ev.Message)
	// Keep warnings and errors always; from info lines keep only the ones
	// that describe tunnel/session/lifecycle state, which is what the
	// timeline is for.
	if ev.Level == "info" && ev.Category == "other" {
		return Event{}, false
	}
	return ev, true
}

func normalizeLevel(l string) string {
	switch strings.ToLower(l) {
	case "error", "err", "fatal":
		return "error"
	case "warn", "warning":
		return "warn"
	default:
		return "info"
	}
}

func categorize(msg string) string {
	l := strings.ToLower(msg)
	switch {
	case strings.Contains(l, "tunnel"):
		return "tunnel"
	case strings.Contains(l, "ntcp"), strings.Contains(l, "ssu"),
		strings.Contains(l, "session"):
		return "transport"
	case strings.Contains(l, "starting"), strings.Contains(l, "reboot"),
		strings.Contains(l, "restarting"), strings.Contains(l, "shutdown"):
		return "lifecycle"
	default:
		return "other"
	}
}

// ReadEvents parses the tail of every router-<name>.log file in logDir and
// returns the newest limit events, newest first. A missing or unreadable
// directory simply yields no events — the timeline says so rather than
// failing the page.
func ReadEvents(logDir string, limit int) []Event {
	if limit <= 0 {
		limit = 100
	}
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return nil
	}
	var events []Event
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "router-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		router := strings.TrimSuffix(strings.TrimPrefix(name, "router-"), ".log")
		events = append(events, readEventsFile(filepath.Join(logDir, name), router)...)
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Time.After(events[j].Time) })
	if len(events) > limit {
		events = events[:limit]
	}
	return events
}

func readEventsFile(path, router string) []Event {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return nil
	}
	start := st.Size() - maxEventFileBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil
	}
	var events []Event
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		if ev, ok := ParseLogLine(router, scanner.Text()); ok {
			events = append(events, ev)
		}
	}
	return events
}

// EventRow is one event as the templates show it: every field precomputed so
// templates only select.
type EventRow struct {
	Time     string
	Router   string
	Level    string
	Category string
	Message  string
}

func eventRows(events []Event, limit int) []EventRow {
	var out []EventRow
	for _, ev := range events {
		if limit > 0 && len(out) >= limit {
			break
		}
		out = append(out, EventRow{
			Time:     ev.Time.Local().Format("15:04:05"),
			Router:   ev.Router,
			Level:    ev.Level,
			Category: ev.Category,
			Message:  ev.Message,
		})
	}
	return out
}

// eventsFor filters a shared event list down to one router.
func eventsFor(events []Event, router string) []Event {
	var out []Event
	for _, ev := range events {
		if ev.Router == router {
			out = append(out, ev)
		}
	}
	return out
}

