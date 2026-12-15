// Package floodfill centralises how the testnet decides whether a router
// runs as a floodfill. Every supported router implementation (i2pd, go-i2p,
// Java I2P) is configured from the same tri-state: an explicit per-router
// choice on the `add` command, otherwise a global default taken from the
// TESTNET_FLOODFILL environment variable (off when unset).
package floodfill

import (
	"fmt"
	"os"
	"strings"
)

// EnvDefault opts every newly added router into (or out of) floodfill when
// the `add` command does not name a mode explicitly. Anything unrecognised
// falls back to off, matching the testnet's conservative default.
const EnvDefault = "TESTNET_FLOODFILL"

// Default reports the global floodfill default: TESTNET_FLOODFILL if it
// parses as a mode, otherwise off.
func Default() bool {
	v := strings.TrimSpace(os.Getenv(EnvDefault))
	if v == "" {
		return false
	}
	on, err := Parse(v)
	if err != nil {
		return false
	}
	return on
}

// Parse interprets a floodfill mode string. Accepted spellings (case- and
// space-insensitive): on/off, true/false, yes/no, 1/0, enable/disable,
// floodfill/nonfloodfill (and nofloodfill). An empty string is an error so
// callers must decide the default themselves.
func Parse(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "on", "true", "yes", "1", "enable", "enabled", "floodfill", "ff":
		return true, nil
	case "off", "false", "no", "0", "disable", "disabled", "nonfloodfill", "nofloodfill":
		return false, nil
	case "":
		return false, fmt.Errorf("empty floodfill mode")
	default:
		return false, fmt.Errorf("unknown floodfill mode %q (want on/off)", s)
	}
}

// Label renders a mode for human-facing output ("floodfill" / "regular").
func Label(on bool) string {
	if on {
		return "floodfill"
	}
	return "regular"
}
