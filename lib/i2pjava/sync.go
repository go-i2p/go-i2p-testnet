package i2pjava

import (
	"context"
	"fmt"

	"go-i2p-testnet/lib/docker_control"

	"github.com/docker/docker/client"
)

// JavaNetDbDir is where the Java router keeps peer RouterInfos inside its
// config directory (/i2p/.i2p/netDb). Java uses the same on-disk layout as
// i2pd and go-i2p — r<X>/routerInfo-<hash>.dat — so the shared-netDb volume
// can be exchanged with it by a straight copy, exactly like the go-i2p node.
const JavaNetDbDir = JavaDataDir + "/netDb"

// JavaRouterInfoPath is where the Java router writes its own router.info,
// beside its netDb. The topology collector reads it to derive the router's
// ident hash, so a Java node's edges can be matched by hash like the others.
const JavaRouterInfoPath = JavaDataDir + "/router.info"

// SyncSharedToNetDb copies all RouterInfos from the shared volume (mounted at
// /shared in the router container) into the Java router's netDb. The Java
// router reads its netDb from disk at startup, so callers restart the router
// after syncing (the same two-pass semantics the i2pd sync uses).
func SyncSharedToNetDb(cli *client.Client, ctx context.Context, containerID string) error {
	cmd := []string{"sh", "-c", fmt.Sprintf(
		"mkdir -p %s && if [ -d /shared/netDb ]; then cp -r /shared/netDb/. %s/; fi",
		JavaNetDbDir, JavaNetDbDir,
	)}
	out, err := docker_control.ExecInContainer(cli, ctx, containerID, cmd)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"containerID": containerID,
			"output":      out,
			"error":       err,
		}).Error("Failed to sync shared netDb into Java container")
		return fmt.Errorf("error syncing shared netDb into Java container: %v", err)
	}
	log.WithField("containerID", containerID).Debug("Synced shared netDb into Java container")
	return nil
}

// SyncNetDbToShared copies the Java router's netDb entries into the shared
// volume. Best effort: like the other node types this re-exports entries the
// router has learned or imported; the router's own RouterInfo is exported by
// the dedicated RouterInfo pass when one is wired for Java.
func SyncNetDbToShared(cli *client.Client, ctx context.Context, containerID string) error {
	cmd := []string{"sh", "-c", fmt.Sprintf(
		"mkdir -p /shared/netDb && if [ -d %s ]; then cp -r %s/. /shared/netDb/; fi",
		JavaNetDbDir, JavaNetDbDir,
	)}
	out, err := docker_control.ExecInContainer(cli, ctx, containerID, cmd)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"containerID": containerID,
			"output":      out,
			"error":       err,
		}).Error("Failed to sync Java netDb to shared volume")
		return fmt.Errorf("error syncing Java netDb to shared volume: %v", err)
	}
	log.WithField("containerID", containerID).Debug("Synced Java netDb to shared volume")
	return nil
}
