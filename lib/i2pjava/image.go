package i2pjava

import (
	"context"
	"fmt"

	"go-i2p-testnet/lib/docker_control"

	"github.com/docker/docker/client"
)

// BuildImage builds the i2p-java-node image from its embedded Dockerfile
// (which is `FROM geti2p/i2p:latest`).
func BuildImage(cli *client.Client, ctx context.Context, noCache bool) error {
	log.WithFields(map[string]interface{}{
		"imageName":  docker_control.I2PJavaNode.ImageName,
		"dockerfile": docker_control.I2PJavaNode.DockerfileName,
		"noCache":    noCache,
	}).Debug("Starting Java I2P Docker image build")
	err := docker_control.BuildDockerImage(cli, ctx, docker_control.I2PJavaNode.ImageName, docker_control.I2PJavaNode.DockerfileName, noCache)
	if err != nil {
		log.WithField("imageName", docker_control.I2PJavaNode.ImageName).WithError(err).Error("Failed to build Java I2P Docker image")
		return fmt.Errorf("error building Java I2P Docker image: %v", err)
	}
	log.WithField("imageName", docker_control.I2PJavaNode.ImageName).Debug("Successfully built Java I2P Docker image")
	return nil
}

// RemoveImage removes the i2p-java-node image.
func RemoveImage(cli *client.Client, ctx context.Context) error {
	log.WithField("imageName", docker_control.I2PJavaNode.ImageName).Debug("Starting Java I2P image removal")
	err := docker_control.RemoveDockerImage(cli, ctx, docker_control.I2PJavaNode.ImageName)
	if err != nil {
		log.WithField("imageName", docker_control.I2PJavaNode.ImageName).WithError(err).Error("Failed to remove Java I2P image")
		return fmt.Errorf("error removing Java I2P image: %v", err)
	}
	log.WithField("imageName", docker_control.I2PJavaNode.ImageName).Debug("Successfully removed Java I2P image")
	return nil
}
