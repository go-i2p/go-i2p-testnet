package web

import (
	"fmt"
	"math"
	"strconv"
	"time"
)

// byteUnits are the binary-prefix letters used by formatBytesValue. The list
// is long enough that a router reporting an absurd bandwidth still lands on a
// real unit instead of running off the end of the string.
const byteUnits = "KMGTPE"

func formatBytesPerSec(v *float64) string {
	if v == nil {
		return "—"
	}
	return formatBytesValue(*v) + "/s"
}

// formatBytesValue is the unit part of the byte formatting, shared so a byte
// count and a rate never drift apart in how they read.
func formatBytesValue(val float64) string {
	const unit = 1024
	if val < unit {
		return fmt.Sprintf("%.0f B", val)
	}
	div, exp := float64(unit), 0
	// exp must stay inside byteUnits: a router-supplied bandwidth can be any
	// JSON number, and indexing past the end of the unit string panics the
	// page render.
	for n := val / unit; n >= unit && exp < len(byteUnits)-1; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", val/div, byteUnits[exp])
}

// maxDurationMs is the largest uptime_ms that still fits in a time.Duration
// (nanoseconds). Routers report this field, so a bogus larger value would
// overflow the multiplication and render a negative or zero uptime.
const maxDurationMs = int64(math.MaxInt64 / int64(time.Millisecond))

func formatDuration(ms *int64) string {
	if ms == nil {
		return "—"
	}
	v := *ms
	if v > maxDurationMs {
		v = maxDurationMs
	}
	d := time.Duration(v) * time.Millisecond
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh %02dm %02ds", h, m, s)
	}
	return fmt.Sprintf("%dm %02ds", m, s)
}

func formatAgo(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < 5*time.Second:
		return "just now"
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + "s ago"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m ago"
	default:
		return t.Local().Format("2006-01-02 15:04:05 MST")
	}
}

// formatClock renders an absolute local timestamp. Every page that shows a
// snapshot needs one so "updated 12s ago" can be checked against a real time.
func formatClock(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("15:04:05 MST")
}

// formatClockFull renders an absolute timestamp including the date.
func formatClockFull(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04:05 MST")
}

func statusClass(state string) string {
	switch state {
	case "up":
		return "ok"
	case "down":
		return "down"
	case "stale":
		return "stale"
	default:
		return "pending"
	}
}

// formatRouterStatus renders the i2p.router.status property per
// implementation. i2pd sends a destination-readiness flag ("0" = not ready,
// "1" = ready); go-i2p sends free text (e.g. "RUNNING"). It is not a
// net-status code, so it must not be reinterpreted through NetStatusName.
func formatRouterStatus(impl, status string) string {
	if status == "" {
		return "—"
	}
	switch impl {
	case "i2pd":
		switch status {
		case "0":
			return "not ready"
		case "1":
			return "ready"
		default:
			return status
		}
	default:
		return status
	}
}

func numI64(v *int64) string {
	if v == nil {
		return "—"
	}
	return strconv.FormatInt(*v, 10)
}

// formatLatency renders a measured control-plane round-trip in milliseconds.
// It is a probe the harness performs itself, so unlike the router-reported
// counters it is always available for a router that answered a poll; nil
// (a failed poll, or a sample from before this field existed) renders "—".
func formatLatency(v *float64) string {
	if v == nil {
		return "—"
	}
	return strconv.FormatFloat(*v, 'f', 0, 64) + " ms"
}

// ptr returns a pointer to v (used for computed durations).
func ptr(v int64) *int64 { return &v }
