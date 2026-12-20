package i2pjava

import (
	"context"
	"fmt"

	"go-i2p-testnet/lib/docker_control"
	"go-i2p-testnet/lib/utils"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
)

// CopyConfigToVolume writes router.config into a volume that will be mounted
// at JavaDataDir. The official geti2p/i2p entrypoint updates this file in
// place (ports, bind host) on every start but preserves the floodfill keys we
// set, so the volume must be a directory mount (not a single-file bind) for
// the entrypoint's atomic rewrite to succeed.
func CopyConfigToVolume(cli *client.Client, ctx context.Context, volumeName, configData string) error {
	log.WithField("volumeName", volumeName).Debug("Starting Java config copy to volume")

	tempContainerConfig := &container.Config{
		Image:      "alpine",
		Tty:        false,
		WorkingDir: JavaDataDir,
		Cmd:        []string{"sh", "-c", "mkdir -p " + JavaDataDir + " && sleep 1d"},
	}
	hostConfig := &container.HostConfig{
		Binds: []string{fmt.Sprintf("%s:%s", volumeName, JavaDataDir)},
	}

	resp, err := cli.ContainerCreate(ctx, tempContainerConfig, hostConfig, nil, nil, "")
	if err != nil {
		return fmt.Errorf("error creating temporary container: %v", err)
	}
	defer func() {
		_ = cli.ContainerRemove(ctx, resp.ID, container.RemoveOptions{Force: true})
	}()

	if err := cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("error starting temporary container: %v", err)
	}

	tarReader, err := utils.CreateTarArchive("router.config", configData)
	if err != nil {
		return fmt.Errorf("error creating tar archive: %v", err)
	}
	if err := cli.CopyToContainer(ctx, resp.ID, JavaDataDir, tarReader, container.CopyToContainerOptions{}); err != nil {
		return fmt.Errorf("error copying config to container: %v", err)
	}

	if err := cli.ContainerStop(ctx, resp.ID, container.StopOptions{}); err != nil {
		return fmt.Errorf("error stopping temporary container: %v", err)
	}

	log.Debug("Successfully copied Java config to volume")
	return nil
}

// CreateRouterContainer sets up a Java I2P router container. The config
// volume is mounted at JavaDataDir so the entrypoint picks up our
// router.config; the shared netDb volume is mounted at /shared for parity
// with the other node types (Java netDb sync is not yet wired).
func CreateRouterContainer(cli *client.Client, ctx context.Context, routerID int, ip, networkName, volumeName string) (string, error) {
	containerName := fmt.Sprintf("router-i2pjava-%d", routerID)

	log.WithFields(map[string]interface{}{
		"routerID":      routerID,
		"containerName": containerName,
		"ip":            ip,
		"networkName":   networkName,
	}).Debug("Starting Java I2P router container creation")

	containerConfig := &container.Config{
		Image: docker_control.I2PJavaNode.ImageName,
		// EXT_PORT is the public I2NP port; IP_ADDR binds the local
		// services (webconsole/SAM) to the container's bridge IP so the
		// dashboard/host can reach them. The entrypoint rewrites the
		// relevant config keys from these.
		Env: []string{
			"EXT_PORT=12345",
			"IP_ADDR=" + ip,
			"JVM_XMX=512m",
		},
	}

	hostConfig := &container.HostConfig{
		// Run an init process as PID 1 so it reaps zombies and forwards
		// signals; without it a stop can race PID-1 death into a zombie
		// that the daemon cannot kill, breaking later restarts.
		Init:  docker_control.Bool(true),
		Binds: []string{
			fmt.Sprintf("%s:%s", volumeName, JavaDataDir),
			fmt.Sprintf("%s:/shared", docker_control.SHARED_VOLUME),
		},
	}

	endpointSettings := &network.EndpointSettings{
		IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: ip},
	}
	networkingConfig := &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{networkName: endpointSettings},
	}

	resp, err := cli.ContainerCreate(ctx, containerConfig, hostConfig, networkingConfig, nil, containerName)
	if err != nil {
		return "", fmt.Errorf("error creating Java router container: %v", err)
	}

	if err := cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("error starting Java router container: %v", err)
	}

	log.WithField("containerID", resp.ID).Debug("Successfully created and started Java I2P router container")
	return resp.ID, nil
}

// CreateConfigVolume creates the per-router config volume.
func CreateConfigVolume(cli *client.Client, ctx context.Context, routerID int) (string, error) {
	volumeName := docker_control.ConfigVolumeName("i2pjava", routerID)
	if _, err := cli.VolumeCreate(ctx, volume.CreateOptions{Name: volumeName}); err != nil {
		return "", fmt.Errorf("error creating Java config volume: %v", err)
	}
	return volumeName, nil
}
