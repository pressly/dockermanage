// Package dockerops holds the label keys and Docker operations that the dockermanage package and
// the dockermanage command share.
package dockerops

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

const (
	// ManagedLabelKey marks containers that dockermanage created. The value is the container type,
	// for example "postgres".
	ManagedLabelKey = "pressly.dockermanage"

	// SessionLabelKey identifies the Manager that started a container.
	SessionLabelKey = ManagedLabelKey + ".session"

	removePollInterval = 100 * time.Millisecond
)

// RemoveContainer force removes a container and its anonymous volumes. A container that does not
// exist is not an error. If Docker is already removing the container, for example because of
// auto-remove, it tries again until the container is gone or the other removal fails.
func RemoveContainer(ctx context.Context, dockerClient *client.Client, containerID string) error {
	ticker := time.NewTicker(removePollInterval)
	defer ticker.Stop()
	for {
		_, err := dockerClient.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{
			Force:         true,
			RemoveVolumes: true,
		})
		switch {
		case err == nil, errdefs.IsNotFound(err):
			return nil
		case !isRemovalInProgress(err):
			return fmt.Errorf("remove container %s: %w", containerID, err)
		}
		// Try again: the other removal can succeed (the next try finds no container) or fail (the
		// next try reports why).
		select {
		case <-ctx.Done():
			return fmt.Errorf("remove container %s: %w", containerID, context.Cause(ctx))
		case <-ticker.C:
		}
	}
}

func isRemovalInProgress(err error) bool {
	return errdefs.IsConflict(err) && strings.Contains(err.Error(), "already in progress")
}
