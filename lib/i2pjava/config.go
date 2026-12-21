package i2pjava

import (
	"fmt"
	"strconv"

	"go-i2p-testnet/lib/utils/logger"
)

var log = logger.GetTestnetLogger()

// JavaDataDir is the Java I2P configuration directory inside the router
// container. The per-router config volume is mounted here, so router.config,
// router.info, keys and logs all live on the volume. It matches the official
// geti2p/i2p image's I2P_DIR_CONFIG (/i2p/.i2p).
const JavaDataDir = "/i2p/.i2p"

// GenerateRouterConfig produces the router.config (Java properties format)
// for one testnet node.
//
// floodfill toggles the Java router's floodfill role. Java I2P has no single
// "floodfill=true" switch the way i2pd/go-i2p do: a router becomes a
// floodfill only when updates are enabled and it is neither dynamic,
// updateable nor hidden, and its configured bandwidth clears the floodfill
// threshold. So "on" sets those four flags to their floodfill-permitting
// values plus a high router.bandwidth; "off" sets router.dynamic=true, which
// is a documented, unconditional floodfill disable. (Java additionally gates
// the advertised "f" capability on measured bandwidth and reachability at
// runtime, so a freshly started isolated router may not advertise "f" until
// it has peers; the testnet reports the configured mode, which is what this
// file controls.)
//
// ip is the container's testnet address, used for i2cp.hostname. The
// container's entrypoint also rewrites the port and bind keys from EXT_PORT /
// IP_ADDR env, so those are belt-and-braces here.
//
// i2pControlPassword enables the I2PControl JSON-RPC endpoint the dashboard
// polls. Java I2P ships I2PControl disabled by default; it is served as the
// /i2pcontrol path under the webconsole (port 7657), so enabling it means
// setting i2pcontrol.enabled plus the i2pd-compatible i2pcontrol.* keys.
func GenerateRouterConfig(routerID int, ip, i2pControlPassword string, floodfill bool) string {
	log.WithFields(map[string]interface{}{
		"routerID":  routerID,
		"ip":        ip,
		"floodfill": floodfill,
	}).Debug("Generating Java I2P router config")

	// Floodfill-permitting flags when on; router.dynamic=true is the
	// documented unconditional disable when off.
	dynamic := "false"
	updateable := "false"
	if !floodfill {
		dynamic = "true"
		updateable = "true"
	}

	return fmt.Sprintf(`# go-i2p-testnet Java I2P node.
# Floodfill: %s (configured mode; Java also gates the advertised "f" cap on
# measured bandwidth/reachability at runtime).
router.updateDisabled=false
router.dynamic=%s
router.updateable=%s
router.hidden=false
router.bandwidth=2048
# Testnet network id. Java 2.14's property is router.networkID (Router.java
# PROP_NETWORK_ID, default 2); "i2p.router.netid" is a no-op. This key lives
# in /i2p/.i2p/router.config, which survives Java's config rewrites.
router.networkID=5
i2np.ntcp.port=12345
i2np.udp.port=12345
i2np.udp.internalPort=12345
i2p.dir.base=/i2p
i2p.dir.config=%s
i2cp.hostname=%s
# I2PControl JSON-RPC, served at the /i2pcontrol path under the webconsole
# (port 7657). Disabled by default in Java I2P; the dashboard polls it like
# the i2pd/go-i2p endpoint.
i2pcontrol.enabled=true
i2pcontrol.requirepass=true
i2pcontrol.password=%s
i2pcontrol.address=%s
i2pcontrol.port=7650
`, strconv.FormatBool(floodfill), dynamic, updateable, JavaDataDir, ip, i2pControlPassword, ip)
}
