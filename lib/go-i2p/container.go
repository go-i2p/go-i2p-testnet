package go_i2p

import (
	"context"
	"fmt"
	"strconv"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"go-i2p-testnet/lib/docker_control"
)

// CreateRouterContainer sets up a router container with its configuration.
func CreateRouterContainer(cli *client.Client, ctx context.Context, routerID int, ip, networkName, configData string, floodfill bool) (string, string, error) {
	containerName := fmt.Sprintf("router-goi2p-%d", routerID)

	log.WithFields(map[string]interface{}{
		"routerID":      routerID,
		"containerName": containerName,
		"ip":            ip,
		"networkName":   networkName,
	}).Debug("Starting router container creation")

	// Create a temporary volume for the configuration. The name carries the
	// implementation prefix like i2pd's and Java's config volumes, so
	// prefix-based cleanup of leftovers can't miss go-i2p volumes.
	volumeName := docker_control.ConfigVolumeName("goi2p", routerID)
	createOptions := volume.CreateOptions{
		Name: volumeName,
	}

	log.WithFields(map[string]interface{}{
		"volumeName": volumeName,
		"routerID":   routerID,
	}).Debug("Creating configuration volume")

	_, err := cli.VolumeCreate(ctx, createOptions)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"volumeName": volumeName,
			"error":      err,
		}).Error("Failed to create volume")
		// No volume exists yet, so return an empty volume name.
		return "", "", fmt.Errorf("error creating volume: %v", err)
	}

	// Copy the configuration data into the volume
	log.WithField("volumeName", volumeName).Debug("Copying configuration to volume")
	err = CopyConfigToVolume(cli, ctx, volumeName, configData)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"volumeName": volumeName,
			"error":      err,
		}).Error("Failed to copy config to volume")
		// Return the volume name so the caller can clean it up: the volume
		// exists even though the copy failed. (Return order is
		// containerID, volumeName, err.)
		return "", volumeName, fmt.Errorf("error copying config to volume: %v", err)
	}

	// Prepare container configuration. Flags are passed on the command line
	// too so they hold even if the config file isn't picked up:
	// - bootstrap.type local: never reseed from clearnet (internal network);
	//   the local bootstrapper imports RouterInfos from known i2pd/Java netDb
	//   paths, one of which (/root/.i2pd/netDb) is bound to the shared netDb.
	// - strict-routerinfo-network-validation=false: peers run netid 5, which
	//   strict validation would reject.
	// Current go-i2p master does NOT exit when bootstrap finds no RouterInfos:
	// it logs "no valid netdb directory found" as a warning and continues with
	// a limited netDb, so the process stays up from the first launch. The retry
	// loop is kept as a safety net for older builds (and for any future fatal
	// bootstrap path): docker restart backoff would grow past the sync window,
	// and the loop keeps the container alive for exec and log capture.
	containerConfig := &container.Config{
		Image: "go-i2p-node",
		Cmd: []string{
			"sh", "-c",
			"while true; do" +
				" go-i2p --bootstrap.type local" +
				" --bootstrap.low-peer-threshold 1" +
				" --bootstrap.emergency-reseed-floor 2" +
				" --netdb.net-id 5" +
				" --netdb.strict-routerinfo-network-validation=false" +
				" --netdb.floodfill-enabled=" + strconv.FormatBool(floodfill) + ";" +
				" echo \"go-i2p exited ($?), retrying in 5s\"; sleep 5;" +
				" done",
		},
	}

	// Host configuration. The shared volume is mounted both at /shared (for
	// the sync commands) and at /root/.i2pd, which puts the shared netDb on
	// the local bootstrapper's search path (/root/.i2pd/netDb).
	hostConfig := &container.HostConfig{
		// Run an init process as PID 1 so it reaps zombies and forwards
		// signals; without it a stop can race PID-1 death into a zombie
		// that the daemon cannot kill, breaking later restarts.
		Init:  docker_control.Bool(true),
		Binds: []string{
			fmt.Sprintf("%s:/root", volumeName), // Mount at /.go-i2p
			fmt.Sprintf("%s:/shared", docker_control.SHARED_VOLUME),
			fmt.Sprintf("%s:/root/.i2pd", docker_control.SHARED_VOLUME),
		},
	}

	// Network settings
	endpointSettings := &network.EndpointSettings{
		IPAMConfig: &network.EndpointIPAMConfig{
			IPv4Address: ip,
		},
	}

	networkingConfig := &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			networkName: endpointSettings,
		},
	}

	log.WithFields(map[string]interface{}{
		"containerName": containerName,
		"image":         containerConfig.Image,
		"volumes":       hostConfig.Binds,
		"ip":            ip,
		"networkName":   networkName,
	}).Debug("Creating container with config")

	// Create the container
	resp, err := cli.ContainerCreate(ctx, containerConfig, hostConfig, networkingConfig, nil, containerName)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"containerName": containerName,
			"error":         err,
		}).Error("Failed to create container")
		// Volume exists; return its name (second slot) so the caller cleans it up.
		return "", volumeName, fmt.Errorf("error creating container: %v", err)
	}

	// Start the container
	log.WithFields(map[string]interface{}{
		"containerID":   resp.ID,
		"containerName": containerName,
	}).Debug("Starting container")
	startOptions := container.StartOptions{}
	if err := cli.ContainerStart(ctx, resp.ID, startOptions); err != nil {
		log.WithFields(map[string]interface{}{
			"containerID":   resp.ID,
			"containerName": containerName,
			"error":         err,
		}).Error("Failed to start container")
		// Volume exists; return its name (second slot) so the caller cleans it up.
		return "", volumeName, fmt.Errorf("error starting container: %v", err)
	}

	log.WithFields(map[string]interface{}{
		"containerID":   resp.ID,
		"volumeName":    volumeName,
		"containerName": containerName,
	}).Debug("Successfully created and started router container")

	return resp.ID, volumeName, nil
}
