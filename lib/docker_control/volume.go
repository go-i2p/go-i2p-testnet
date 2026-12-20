package docker_control

import (
	"context"
	"fmt"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
)

const SHARED_VOLUME = "go-i2p-testnet-shared"

// TestnetVolumePrefix matches every per-router config volume this tool
// creates, regardless of implementation (goi2p_, i2pd_, i2pjava_).
const TestnetVolumePrefix = "_config"

// ConfigVolumeName returns the per-router config volume name for an
// implementation prefix ("goi2p", "i2pd", "i2pjava") and router ID. All
// implementations share this naming scheme so prefix-based cleanup of
// leftovers is uniform.
func ConfigVolumeName(impl string, routerID int) string {
	return fmt.Sprintf("%s_router%d%s", impl, routerID, TestnetVolumePrefix)
}

// StaleTestnetState reports Docker resources left over from a previous run:
// the testnet network, the shared volume, per-router config volumes, and
// router containers. Docker's VolumeCreate silently reuses an existing
// volume name, so without this check `start` would remount prior-run key
// material and netDb instead of failing loudly.
func StaleTestnetState(cli *client.Client, ctx context.Context, networkName string) ([]string, error) {
	var stale []string

	networks, err := cli.NetworkList(ctx, network.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing networks: %w", err)
	}
	for _, net := range networks {
		if net.Name == networkName {
			stale = append(stale, fmt.Sprintf("network %s", networkName))
			break
		}
	}

	vols, err := cli.VolumeList(ctx, volume.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing volumes: %w", err)
	}
	for _, v := range vols.Volumes {
		if v.Name == SHARED_VOLUME || strings.HasSuffix(v.Name, TestnetVolumePrefix) {
			stale = append(stale, fmt.Sprintf("volume %s", v.Name))
		}
	}

	containers, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	for _, c := range containers {
		for _, n := range c.Names {
			if strings.HasPrefix(n, "/router-") {
				stale = append(stale, fmt.Sprintf("container %s", strings.TrimPrefix(n, "/")))
				break
			}
		}
	}
	return stale, nil
}

// RemoveStaleTestnetState deletes the leftover resources reported by
// StaleTestnetState. Containers are force-removed first, then volumes, then
// the network.
func RemoveStaleTestnetState(cli *client.Client, ctx context.Context, networkName string) error {
	containers, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return fmt.Errorf("listing containers: %w", err)
	}
	for _, c := range containers {
		for _, n := range c.Names {
			if strings.HasPrefix(n, "/router-") {
				if err := cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true}); err != nil {
					return fmt.Errorf("removing container %s: %w", n, err)
				}
			}
		}
	}

	vols, err := cli.VolumeList(ctx, volume.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing volumes: %w", err)
	}
	for _, v := range vols.Volumes {
		if v.Name == SHARED_VOLUME || strings.HasSuffix(v.Name, TestnetVolumePrefix) {
			if err := cli.VolumeRemove(ctx, v.Name, true); err != nil {
				return fmt.Errorf("removing volume %s: %w", v.Name, err)
			}
		}
	}

	if err := cli.NetworkRemove(ctx, networkName); err != nil {
		return fmt.Errorf("removing network %s: %w", networkName, err)
	}
	return nil
}

func CreateSharedVolume(cli *client.Client, ctx context.Context) (string, error) {
	//volumeName := "go-i2p-shared"

	log.WithField("volumeName", SHARED_VOLUME).Debug("Starting Docker volume creation")

	createOptions := volume.CreateOptions{
		Name: SHARED_VOLUME,
	}

	log.WithFields(map[string]interface{}{
		"volumeName": SHARED_VOLUME,
		"options":    createOptions,
	}).Debug("Creating Docker volume")

	_, err := cli.VolumeCreate(ctx, createOptions)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"volumeName": SHARED_VOLUME,
			"error":      err,
		}).Error("Failed to create Docker volume")
		return "", fmt.Errorf("error creating shared volume: %v", err)
	}
	log.WithField("volumeName", SHARED_VOLUME).Debug("Successfully created shared Docker volume")
	return SHARED_VOLUME, nil
}
