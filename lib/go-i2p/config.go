package go_i2p

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"go-i2p-testnet/lib/utils"
	"go-i2p-testnet/lib/utils/logger"
)

var log = logger.GetTestnetLogger()

func CopyConfigToVolume(cli *client.Client, ctx context.Context, volumeName, configData string) error {
	log.WithField("volumeName", volumeName).Debug("Starting config copy to volume")

	tempContainerConfig := &container.Config{
		Image:      "alpine",
		Tty:        false,
		WorkingDir: "/config",
		Cmd:        []string{"sh", "-c", "sleep 1d"},
	}

	hostConfig := &container.HostConfig{
		Binds: []string{
			fmt.Sprintf("%s:/config", volumeName),
		},
	}

	log.WithFields(map[string]interface{}{
		"image":      tempContainerConfig.Image,
		"volumeName": volumeName,
	}).Debug("Creating temporary container")

	resp, err := cli.ContainerCreate(ctx, tempContainerConfig, hostConfig, nil, nil, "")
	if err != nil {
		log.WithError(err).Error("Failed to create temporary container")
		return fmt.Errorf("error creating temporary container: %v", err)
	}
	defer func() {
		log.WithField("containerID", resp.ID).Debug("Removing temporary container")
		RemoveOptions := container.RemoveOptions{Force: true}
		err := cli.ContainerRemove(ctx, resp.ID, RemoveOptions)
		if err != nil {
			log.WithError(err).Error("Failed to remove temporary container")
		}
	}()

	log.WithField("containerID", resp.ID).Debug("Starting temporary container")
	StartOptions := container.StartOptions{}
	if err := cli.ContainerStart(ctx, resp.ID, StartOptions); err != nil {
		log.WithError(err).Error("Failed to start temporary container")
		return fmt.Errorf("error starting temporary container: %v", err)
	}

	log.Debug("Creating tar archive of config data")
	// The volume is later mounted at /root in the router container, so this
	// lands at /root/.go-i2p/config.yaml where go-i2p looks by default.
	tarReader, err := utils.CreateTarArchive(".go-i2p/config.yaml", configData)
	if err != nil {
		log.WithError(err).Error("Failed to create tar archive")
		return fmt.Errorf("error creating tar archive: %v", err)
	}

	log.WithField("containerID", resp.ID).Debug("Copying config to container")
	err = cli.CopyToContainer(ctx, resp.ID, "/config", tarReader, container.CopyToContainerOptions{})
	if err != nil {
		log.WithError(err).Error("Failed to copy config to container")
		return fmt.Errorf("error copying to container: %v", err)
	}

	log.WithField("containerID", resp.ID).Debug("Stopping temporary container")
	StopOptions := container.StopOptions{}
	if err := cli.ContainerStop(ctx, resp.ID, StopOptions); err != nil {
		log.WithError(err).Error("Failed to stop temporary container")
		return fmt.Errorf("error stopping temporary container: %v", err)
	}

	log.Debug("Successfully copied config to volume")
	return nil
}

// GenerateRouterConfig produces the config.yaml for a go-i2p testnet node.
// The testnet network is internal-only, so the router must bootstrap from its
// local netDb (populated via the sync commands) instead of clearnet reseed
// servers. All paths use the binary's defaults under /root/.go-i2p, which
// live on the per-router volume mounted at /root.
//
// i2pControlPassword enables the I2PControl JSON-RPC endpoint the testnet
// dashboard polls. go-i2p binds it to localhost by default, which is
// unreachable across container boundaries; we bind it to the container's
// testnet IP with an explicit plaintext allowance (the bridge is
// internal-only) and a non-default password, which is also what go-i2p's
// own bind policy requires for non-loopback binds. The password lives only
// in this config file on the router volume and is never logged.
//
// routerIP is the container's testnet IP (e.g. 172.28.0.6). It is published
// via router.external_address so go-i2p advertises host=/port= in its
// RouterInfo instead of a caps-only address. On the internal-only bridge the
// public-routability gate would otherwise reject the private container IP and
// produce a caps-only RI (host=::) that peers cannot dial back — the documented
// inbound gap. external_address is the operator override that bypasses that
// gate; the port is omitted so each transport advertises its own bound port
// with this host. Requires a go-i2p build with router.external_address support
// (image rebuilt from latest master).
//
// floodfill toggles netdb.floodfill_enabled, which makes go-i2p serve the
// floodfill role (answer DatabaseStore lookups, re-flood accepted entries)
// and advertise the "f" capability in its RouterInfo. The testnet defaults
// routers to non-floodfill; see lib/floodfill.
func GenerateRouterConfig(routerID int, routerIP, i2pControlPassword string, floodfill bool) string {
	log.WithFields(map[string]interface{}{
		"routerID":  routerID,
		"routerIP":  routerIP,
		"floodfill": floodfill,
	}).Debug("Generating go-i2p router config")
	return `# go-i2p testnet node: bootstrap only from the local netDb,
# never from clearnet reseed servers (the network is internal-only).
router:
  # Publish the container's bridge IP as the reachable address so peers on the
  # same internal bridge can dial back inbound. Without this, go-i2p's
  # public-routability gate rejects the private IP and publishes a caps-only
  # RI (host=::). Port omitted: each transport advertises its own bound port.
  external_address: "` + routerIP + `"
bootstrap:
  type: local
  low-peer-threshold: 1
  # Small testnet: only 4 i2pd RouterInfos are available, so lower the
  # emergency-reseed floor from the default (40) to 2. Below this RouterInfo
  # count go-i2p gates startup and never starts I2PControl/transports, so the
  # node stays "down" on a small testnet. Requires a go-i2p build that honors
  # this flag (image rebuilt from latest master).
  emergency-reseed-floor: 2
netdb:
  # Advertise and accept network ID 5 to match the i2pd routers (i2pd.conf
  # netid = 5). go-i2p defaults to netId 2 (production), which i2pd rejects
  # on NTCP2/SSU2 handshakes ("networkID 2 mismatch. Expected 5"). Requires a
  # go-i2p build with netdb.net_id support (image rebuilt from latest master).
  net_id: "5"
  # peers run netid 5; strict validation would reject their RouterInfos
  strict-routerinfo-network-validation: false
  # Serve the floodfill role: answer DatabaseStore lookups, re-flood accepted
  # entries, and advertise the "f" capability in the RouterInfo. The container
  # also passes --netdb.floodfill-enabled, which is the authoritative binding
  # (viper key netdb.floodfill_enabled); this line keeps the file self-documenting.
  floodfill_enabled: ` + strconv.FormatBool(floodfill) + `
i2pcontrol:
  enabled: true
  address: "0.0.0.0:7650"
  password: "` + yamlEscapeDoubleQuoted(i2pControlPassword) + `"
  use_https: false
  # The testnet bridge is internal-only; go-i2p requires this explicit
  # opt-in for a non-loopback plaintext bind instead of silently allowing it.
  allow_plaintext_non_loopback: true
`
}

// yamlEscapeDoubleQuoted escapes a value for embedding inside a YAML
// double-quoted scalar. The I2PControl password comes from an operator-set
// environment variable and may contain a double quote or backslash, which
// would otherwise terminate the scalar early and make the router fail to
// parse its config (I2PControl never comes up, and the dashboard shows the
// router down with no obvious cause). Backslash must be escaped first so the
// quote escape is not double-processed.
func yamlEscapeDoubleQuoted(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}
