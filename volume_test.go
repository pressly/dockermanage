package dockermanage

import (
	"context"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
	"github.com/pressly/dockermanage/internal/dockertesting"
	"github.com/stretchr/testify/require"
)

func TestStartWithName(t *testing.T) {
	t.Parallel()

	dockertesting.Require(t)
	ctx := t.Context()
	manager, err := New()
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		require.NoError(t, manager.RemoveAll(cleanupCtx))
		require.NoError(t, manager.Close())
	})
	name := "dockermanage-test-" + manager.sessionID
	container, err := manager.Start(ctx, "postgres:18-alpine", WithName(name), WithCmd("sleep", "infinity"))
	require.NoError(t, err)
	inspectResult, err := manager.dockerClient.ContainerInspect(ctx, container.ID(), client.ContainerInspectOptions{})
	require.NoError(t, err)
	require.Equal(t, "/"+name, inspectResult.Container.Name)
}

// TestRemoveDeletesAnonymousVolumes covers images that declare a VOLUME, such as postgres. Remove
// used to leave one anonymous volume for each container.
func TestRemoveDeletesAnonymousVolumes(t *testing.T) {
	t.Parallel()

	dockertesting.Require(t)
	ctx := t.Context()
	manager, err := New()
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		require.NoError(t, manager.RemoveAll(cleanupCtx))
		require.NoError(t, manager.Close())
	})
	container, err := manager.Start(ctx, "postgres:18-alpine", WithCmd("sleep", "infinity"))
	require.NoError(t, err)

	inspectResult, err := manager.dockerClient.ContainerInspect(ctx, container.ID(), client.ContainerInspectOptions{})
	require.NoError(t, err)
	var volumeNames []string
	for _, mountPoint := range inspectResult.Container.Mounts {
		if mountPoint.Type == mount.TypeVolume {
			volumeNames = append(volumeNames, mountPoint.Name)
		}
	}
	require.NotEmpty(t, volumeNames)

	require.NoError(t, container.Remove(ctx))
	for _, volumeName := range volumeNames {
		_, err := manager.dockerClient.VolumeInspect(ctx, volumeName, client.VolumeInspectOptions{})
		require.True(t, errdefs.IsNotFound(err), "volume %s still exists: %v", volumeName, err)
	}
}
