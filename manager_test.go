package dockermanage_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pressly/dockermanage"
	"github.com/pressly/dockermanage/internal/dockerops"
	"github.com/pressly/dockermanage/internal/dockertesting"
	"github.com/pressly/dockermanage/postgres"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// idleImage is an image that is already present for the postgres tests. With WithCmd, it runs a
// command that does nothing.
const idleImage = postgres.DefaultImage

func newManager(t *testing.T) *dockermanage.Manager {
	t.Helper()
	dockertesting.Require(t)
	manager, err := dockermanage.New()
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, manager.RemoveAll(context.WithoutCancel(t.Context())))
		assert.NoError(t, manager.Close())
	})
	return manager
}

// idleCmd keeps a container running without doing any work. It exits on SIGTERM, so that Stop does
// not wait 10s for Docker to kill it: a plain "sleep" as PID 1 ignores SIGTERM.
var idleCmd = []string{"sh", "-c", "trap 'exit 0' TERM; sleep infinity & wait"}

// startIdle starts a container that stays running without doing any work.
func startIdle(
	t *testing.T,
	manager *dockermanage.Manager,
	options ...dockermanage.StartOption,
) *dockermanage.Container {
	t.Helper()
	options = append(options, dockermanage.WithCmd(idleCmd...))
	container, err := manager.Start(t.Context(), idleImage, options...)
	require.NoError(t, err)
	return container
}

func TestStartMultiplePorts(t *testing.T) {
	t.Parallel()

	container := startIdle(
		t,
		newManager(t),
		dockermanage.WithPort(5432),
		dockermanage.WithPort(8080),
	)
	postgresAddr, err := container.Addr(5432)
	require.NoError(t, err)
	otherAddr, err := container.Addr(8080)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(postgresAddr, "127.0.0.1:"), postgresAddr)
	require.True(t, strings.HasPrefix(otherAddr, "127.0.0.1:"), otherAddr)
	require.NotEqual(t, postgresAddr, otherAddr)

	_, err = container.Addr(9999)
	require.ErrorContains(t, err, "not published")
}

func TestStartWithUnspecifiedHostIP(t *testing.T) {
	t.Parallel()

	container := startIdle(
		t,
		newManager(t),
		dockermanage.WithPort(5432),
		dockermanage.WithHostIP("0.0.0.0"),
	)
	addr, err := container.Addr(5432)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(addr, "127.0.0.1:"), addr)
}

func TestStartWithCmd(t *testing.T) {
	t.Parallel()

	container, err := newManager(t).Start(t.Context(), idleImage, dockermanage.WithCmd("sleep", "infinity"))
	require.NoError(t, err)
	var stdout bytes.Buffer
	result, err := container.Exec(t.Context(), []string{"cat", "/proc/1/cmdline"}, dockermanage.WithStdout(&stdout))
	require.NoError(t, err)
	require.Equal(t, 0, result.ExitCode)
	require.Equal(t, "sleep\x00infinity\x00", stdout.String())
}

func TestStartWithEntrypoint(t *testing.T) {
	t.Parallel()

	// The postgres image entrypoint is docker-entrypoint.sh. Replace it with sleep, and pass the
	// argument with WithCmd.
	container, err := newManager(t).Start(
		t.Context(),
		idleImage,
		dockermanage.WithEntrypoint("sleep"),
		dockermanage.WithCmd("infinity"),
	)
	require.NoError(t, err)
	var stdout bytes.Buffer
	result, err := container.Exec(t.Context(), []string{"cat", "/proc/1/cmdline"}, dockermanage.WithStdout(&stdout))
	require.NoError(t, err)
	require.Equal(t, 0, result.ExitCode)
	require.Equal(t, "sleep\x00infinity\x00", stdout.String())
}

func TestRemoveAllOnlyAffectsOwnContainers(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	firstManager := newManager(t)
	secondManager := newManager(t)
	startIdle(t, firstManager)
	secondContainer := startIdle(t, secondManager)

	require.NoError(t, firstManager.RemoveAll(ctx))

	firstIDs, err := firstManager.ListAll(ctx)
	require.NoError(t, err)
	require.Empty(t, firstIDs)
	secondIDs, err := secondManager.ListAll(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{secondContainer.ID()}, secondIDs)
}

func TestSessionLabelCannotBeOverridden(t *testing.T) {
	t.Parallel()

	manager := newManager(t)
	container := startIdle(t, manager, dockermanage.WithLabel(dockerops.SessionLabelKey, "other"))
	require.NotEqual(t, "other", container.Labels()[dockerops.SessionLabelKey])

	containerIDs, err := manager.ListAll(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{container.ID()}, containerIDs)
}

func TestStopAll(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	manager := newManager(t)
	container := startIdle(t, manager)
	require.NoError(t, manager.StopAll(ctx))

	// A stopped container cannot run commands, and ListAll still includes it.
	_, err := container.Exec(ctx, []string{"true"})
	require.Error(t, err)
	containerIDs, err := manager.ListAll(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{container.ID()}, containerIDs)
}

// TestStopWithStopTimeout uses a command that ignores the stop signal, so Stop takes the full stop
// timeout.
func TestStopWithStopTimeout(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	container, err := newManager(t).Start(
		ctx,
		idleImage,
		dockermanage.WithCmd("sleep", "infinity"),
		dockermanage.WithStopTimeout(time.Second),
	)
	require.NoError(t, err)
	started := time.Now()
	require.NoError(t, container.Stop(ctx))
	require.Less(t, time.Since(started), 5*time.Second)
}

func TestExecExitCode(t *testing.T) {
	t.Parallel()

	container := startIdle(t, newManager(t))
	// The exit code used to be read before Docker recorded it, which could report 0 for a failed
	// command. Run it several times to make that race likely.
	for range 20 {
		var stderr bytes.Buffer
		result, err := container.Exec(
			t.Context(),
			[]string{"sh", "-c", "echo failed >&2; exit 3"},
			dockermanage.WithStderr(&stderr),
		)
		require.NoError(t, err)
		require.Equal(t, 3, result.ExitCode)
		require.Equal(t, "failed\n", stderr.String())
	}
}

func TestExecMissingBinary(t *testing.T) {
	t.Parallel()

	container := startIdle(t, newManager(t))
	var output bytes.Buffer
	result, err := container.Exec(
		t.Context(),
		[]string{"does-not-exist"},
		dockermanage.WithStdout(&output),
		dockermanage.WithStderr(&output),
	)
	require.NoError(t, err)
	// The exit code and the message come from the container runtime, so check only the basics.
	require.NotEqual(t, 0, result.ExitCode)
	require.Contains(t, output.String(), "does-not-exist")
}

func TestExecWithEnv(t *testing.T) {
	t.Parallel()

	container := startIdle(t, newManager(t), dockermanage.WithEnv("FROM_START", "start"))
	var stdout bytes.Buffer
	result, err := container.Exec(
		t.Context(),
		[]string{"sh", "-c", `echo "$FROM_START $FROM_EXEC"`},
		dockermanage.WithEnv("FROM_EXEC", "exec"),
		dockermanage.WithStdout(&stdout),
	)
	require.NoError(t, err)
	require.Equal(t, 0, result.ExitCode)
	require.Equal(t, "start exec\n", stdout.String())
}

// TestExecReturnsWhenContextIsDone covers a command that does not exit. Exec used to block until
// the command exited, because the attached connection does not follow ctx.
func TestExecReturnsWhenContextIsDone(t *testing.T) {
	t.Parallel()

	container := startIdle(t, newManager(t))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	started := time.Now()
	_, err := container.Exec(ctx, []string{"sleep", "60"})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(started), 15*time.Second)
}

func TestRemoveWithAutoRemove(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	manager := newManager(t)
	for range 3 {
		container := startIdle(t, manager, dockermanage.WithAutoRemove())
		require.NoError(t, container.Stop(ctx))
		require.NoError(t, container.Remove(ctx))
	}
	containerIDs, err := manager.ListAll(ctx)
	require.NoError(t, err)
	require.Empty(t, containerIDs)
}

func TestStartFailureRemovesContainer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	// Publish a port that Docker picks, then ask for the same host port again. The second start
	// fails after the container is created, because the port is already allocated.
	first := startIdle(t, newManager(t), dockermanage.WithPort(5432))
	addr, err := first.Addr(5432)
	require.NoError(t, err)
	_, portText, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	hostPort, err := strconv.Atoi(portText)
	require.NoError(t, err)

	manager := newManager(t)
	_, err = manager.Start(
		ctx,
		idleImage,
		dockermanage.WithCmd(idleCmd...),
		dockermanage.WithPortBinding(5432, hostPort),
	)
	require.Error(t, err)
	containerIDs, err := manager.ListAll(ctx)
	require.NoError(t, err)
	require.Empty(t, containerIDs)
}

// TestStartReportsImmediateExit covers a container that exits before Start reads its ports. Start
// used to report "no host port found" and remove the container, which hid the real cause.
func TestStartReportsImmediateExit(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	container, err := newManager(t).Start(
		ctx,
		idleImage,
		dockermanage.WithEntrypoint("sh", "-c", "echo boom >&2; exit 7"),
		dockermanage.WithPort(5432),
	)
	if err == nil {
		// The container was still running when Start read its ports. WaitReady must then report the
		// exit.
		err = container.WaitReady(ctx, func(context.Context, *dockermanage.Container) error {
			return errors.New("not ready")
		})
	}
	require.ErrorContains(t, err, "container exited with code 7")
	require.ErrorContains(t, err, "boom")
}

// TestStartReportsImmediateExitWithAutoRemove covers a container that exits and that Docker removes
// before Start reads its ports.
func TestStartReportsImmediateExitWithAutoRemove(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	manager := newManager(t)
	container, err := manager.Start(
		ctx,
		idleImage,
		dockermanage.WithEntrypoint("sh", "-c", "exit 7"),
		dockermanage.WithPort(5432),
		dockermanage.WithAutoRemove(),
	)
	if err == nil {
		err = container.WaitReady(ctx, func(context.Context, *dockermanage.Container) error {
			return errors.New("not ready")
		})
	}
	require.Error(t, err)
	message := err.Error()
	require.True(
		t,
		strings.Contains(message, "auto-remove") ||
			strings.Contains(message, "exited with code 7") ||
			strings.Contains(message, "no longer exists"),
		message,
	)
}

func TestWaitReadyCancelsBlockingCheckWhenContainerExits(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	container, err := newManager(t).Start(
		ctx,
		idleImage,
		dockermanage.WithEntrypoint("sh", "-c", "sleep 1; echo bye >&2; exit 3"),
	)
	require.NoError(t, err)
	started := time.Now()
	err = container.WaitReady(ctx, func(ctx context.Context, _ *dockermanage.Container) error {
		<-ctx.Done()
		return ctx.Err()
	})
	require.ErrorContains(t, err, "container exited with code 3")
	require.ErrorContains(t, err, "bye")
	require.Less(t, time.Since(started), 15*time.Second)
}

func TestWaitReadyTimeoutIncludesContainerLog(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	container, err := newManager(t).Start(
		ctx,
		idleImage,
		dockermanage.WithEntrypoint("sh", "-c", "echo still-starting; exec sleep infinity"),
		dockermanage.WithStopTimeout(0),
	)
	require.NoError(t, err)
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err = container.WaitReady(waitCtx, func(context.Context, *dockermanage.Container) error {
		return errors.New("not ready")
	}, dockermanage.WithPollInterval(100*time.Millisecond))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "still-starting")
}

func TestStartWithEntrypointDoesNotUseImageCmd(t *testing.T) {
	t.Parallel()

	// The postgres image CMD is "postgres". Docker does not pass it to a replaced entrypoint.
	container, err := newManager(t).Start(t.Context(), idleImage, dockermanage.WithEntrypoint("sleep", "infinity"))
	require.NoError(t, err)
	var stdout bytes.Buffer
	result, err := container.Exec(t.Context(), []string{"cat", "/proc/1/cmdline"}, dockermanage.WithStdout(&stdout))
	require.NoError(t, err)
	require.Equal(t, 0, result.ExitCode)
	require.Equal(t, "sleep\x00infinity\x00", stdout.String())
}

func TestWaitReadyReportsExitedContainer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	// Without a password, the postgres image prints an error and exits.
	container, err := newManager(t).Start(ctx, postgres.DefaultImage)
	require.NoError(t, err)

	started := time.Now()
	err = container.WaitReady(ctx, func(context.Context, *dockermanage.Container) error {
		return context.DeadlineExceeded
	}, dockermanage.WithPollInterval(100*time.Millisecond))
	require.ErrorContains(t, err, "container exited with code 1")
	require.ErrorContains(t, err, "POSTGRES_PASSWORD")
	require.Less(t, time.Since(started), 20*time.Second)
	require.ErrorContains(t, err, "last log lines")
}

func TestHealthyWithoutHealthCheck(t *testing.T) {
	t.Parallel()

	container := startIdle(t, newManager(t))
	started := time.Now()
	err := container.WaitReady(t.Context(), dockermanage.Healthy)
	require.ErrorContains(t, err, "container has no health check")
	require.Less(t, time.Since(started), 5*time.Second)
}
