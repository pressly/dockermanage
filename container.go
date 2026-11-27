package dockermanage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

const (
	defaultReadinessTimeout  = 30 * time.Second
	defaultReadinessInterval = 500 * time.Millisecond
	execPollInterval         = 50 * time.Millisecond
)

// ReadinessFunc reports whether a container is ready. Return a non-nil error to check again.
type ReadinessFunc func(ctx context.Context, container *Container) error

// Container is a container that a [Manager] started.
type Container struct {
	manager   *Manager
	id        string
	image     string
	host      string
	hostPorts map[int]int
	labels    map[string]string
	// waitExit blocks until the container exits and returns an error that describes the exit. It
	// returns nil when ctx is done or when it cannot watch the container. readLogTail returns the
	// last lines of the container log. Both are nil in unit tests that do not use Docker.
	waitExit    func(ctx context.Context) error
	readLogTail func(ctx context.Context) string
}

// ID returns the Docker container ID.
func (c *Container) ID() string {
	return c.id
}

// Image returns the image the container was started from.
func (c *Container) Image() string {
	return c.image
}

// Addr returns a "host:port" address to connect to a published TCP container port, for example
// "127.0.0.1:54321". The host is the bind address from [WithHostIP]. If the bind address is
// unspecified (0.0.0.0 or ::), the host is the remote Docker host name, or a loopback address for a
// local Docker daemon.
func (c *Container) Addr(containerPort int) (string, error) {
	hostPort, ok := c.hostPorts[containerPort]
	if !ok {
		return "", fmt.Errorf("container port %d is not published; use WithPort or WithPortBinding", containerPort)
	}
	return net.JoinHostPort(c.host, strconv.Itoa(hostPort)), nil
}

// Labels returns a copy of the labels that this package set on the container, including the
// labels from [WithLabel]. It does not include labels from the image.
func (c *Container) Labels() map[string]string {
	return maps.Clone(c.labels)
}

// WaitReady calls readiness until it returns nil or ctx is done. If ctx has no deadline, WaitReady
// gives up after 30s. For an image that defines a HEALTHCHECK, use [Healthy] as readiness.
//
// If the container exits while WaitReady waits, WaitReady cancels the running check and returns at
// once. The error has the exit code and the last lines of the container log. A timeout error also
// has the last lines of the log.
func (c *Container) WaitReady(ctx context.Context, readiness ReadinessFunc, options ...WaitOption) error {
	if readiness == nil {
		return errors.New("readiness function must not be nil")
	}
	cfg := &waitConfig{
		interval: defaultReadinessInterval,
	}
	for _, option := range options {
		if option == nil {
			return errors.New("option must not be nil")
		}
		if err := option.applyWait(cfg); err != nil {
			return err
		}
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultReadinessTimeout)
		defer cancel()
	}
	if err := context.Cause(ctx); err != nil {
		return fmt.Errorf("container %s did not become ready: %w", c.id, err)
	}

	// waitCtx ends when ctx ends or when the container exits. The exit error is its cause.
	waitCtx, cancelWait := context.WithCancelCause(ctx)
	exitWatchDone := make(chan struct{})
	defer func() {
		cancelWait(nil)
		<-exitWatchDone
	}()
	go func() {
		defer close(exitWatchDone)
		if c.waitExit == nil {
			return
		}
		if exitErr := c.waitExit(waitCtx); exitErr != nil {
			cancelWait(&containerExitedError{cause: exitErr})
		}
	}()

	var lastErr error
	for {
		readinessErr := readiness(waitCtx, c)
		if readinessErr == nil {
			c.manager.logger.DebugContext(ctx, "docker container ready", slog.String("container_id", c.id))
			return nil
		}
		if stopErr, ok := errors.AsType[*stopWaitError](readinessErr); ok {
			return fmt.Errorf("container %s did not become ready: %w", c.id, stopErr.cause)
		}
		// A check that ends because the context ended only repeats the context error. Keep the last
		// error that says why the container is not ready.
		if waitCtx.Err() == nil || !isContextError(readinessErr) {
			lastErr = readinessErr
		}
		timer := time.NewTimer(cfg.interval)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return c.notReadyError(ctx, context.Cause(waitCtx), lastErr)
		case <-timer.C:
		}
	}
}

// Healthy is a [ReadinessFunc] that waits until Docker reports the container as healthy. Use it
// with images that define a HEALTHCHECK. If the container has no health check, [Container.WaitReady]
// returns an error at once.
func Healthy(ctx context.Context, c *Container) error {
	inspectResult, err := c.manager.dockerClient.ContainerInspect(ctx, c.id, client.ContainerInspectOptions{})
	if err != nil {
		return fmt.Errorf("inspect container: %w", err)
	}
	state := inspectResult.Container.State
	if state == nil || state.Health == nil {
		return &stopWaitError{cause: errors.New("container has no health check")}
	}
	if state.Health.Status == container.Healthy {
		return nil
	}
	err = fmt.Errorf("health status is %s", state.Health.Status)
	if healthLog := state.Health.Log; len(healthLog) > 0 && healthLog[len(healthLog)-1] != nil {
		if output := strings.TrimSpace(healthLog[len(healthLog)-1].Output); output != "" {
			err = fmt.Errorf("%w: %s", err, output)
		}
	}
	return err
}

// stopWaitError makes [Container.WaitReady] return at once, because checking again cannot succeed.
type stopWaitError struct {
	cause error
}

func (e *stopWaitError) Error() string { return e.cause.Error() }

func (e *stopWaitError) Unwrap() error { return e.cause }

// containerExitedError is the cause of the wait context when the container exits.
type containerExitedError struct {
	cause error
}

func (e *containerExitedError) Error() string { return e.cause.Error() }

func (e *containerExitedError) Unwrap() error { return e.cause }

func (c *Container) notReadyError(ctx context.Context, cause, lastErr error) error {
	if exitedErr, ok := errors.AsType[*containerExitedError](cause); ok {
		return fmt.Errorf("container %s did not become ready: %w", c.id, exitedErr.cause)
	}
	var logSuffix string
	if c.readLogTail != nil {
		if logTail := c.readLogTail(ctx); logTail != "" {
			logSuffix = "; last log lines:\n" + logTail
		}
	}
	if lastErr == nil {
		return fmt.Errorf("container %s did not become ready: %w%s", c.id, cause, logSuffix)
	}
	return fmt.Errorf("container %s did not become ready: %w: last error: %w%s", c.id, cause, lastErr, logSuffix)
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// ExecResult holds the outcome of a command run with [Container.Exec].
type ExecResult struct {
	ExitCode int
}

// Exec runs a command with its arguments inside the running container. Use [WithStdout] and
// [WithStderr] to read its output, and [WithEnv] to set environment variables. A non-zero exit code
// is not an error; check [ExecResult.ExitCode].
//
// If ctx is done before the command exits, Exec returns the context error. Docker cannot stop an
// exec process, so the command can continue to run inside the container.
func (c *Container) Exec(ctx context.Context, cmd []string, options ...ExecOption) (*ExecResult, error) {
	if len(cmd) == 0 {
		return nil, errors.New("cmd must not be empty")
	}
	cfg := &execConfig{
		stdout: io.Discard,
		stderr: io.Discard,
	}
	for _, option := range options {
		if option == nil {
			return nil, errors.New("option must not be nil")
		}
		if err := option.applyExec(cfg); err != nil {
			return nil, err
		}
	}
	stdout, stderr := cfg.stdout, cfg.stderr
	dockerClient := c.manager.dockerClient

	createResult, err := dockerClient.ExecCreate(ctx, c.id, client.ExecCreateOptions{
		Cmd:          slices.Clone(cmd),
		Env:          cfg.envVars,
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return nil, fmt.Errorf("exec create: %w", err)
	}
	attachResult, err := dockerClient.ExecAttach(ctx, createResult.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, fmt.Errorf("exec attach: %w", err)
	}
	defer attachResult.Close()
	// The attached connection does not follow ctx after the handshake. Close it when ctx is done,
	// so that a command that does not exit cannot block Exec.
	stopCloseOnDone := context.AfterFunc(ctx, attachResult.Close)
	defer stopCloseOnDone()

	_, copyErr := stdcopy.StdCopy(stdout, stderr, attachResult.Reader)
	if ctxErr := context.Cause(ctx); ctxErr != nil {
		return nil, fmt.Errorf("exec: %w", ctxErr)
	}
	if copyErr != nil {
		return nil, fmt.Errorf("exec stream: %w", copyErr)
	}
	exitCode, err := c.waitExecExit(ctx, createResult.ID)
	if err != nil {
		return nil, err
	}
	c.manager.logger.DebugContext(
		ctx,
		"docker exec completed",
		slog.String("container_id", c.id),
		slog.Int("exit_code", exitCode),
	)
	return &ExecResult{ExitCode: exitCode}, nil
}

// Stop asks the container to exit, and kills it if it does not exit within the stop timeout. See
// [WithStopTimeout].
func (c *Container) Stop(ctx context.Context) error {
	return c.manager.stopContainer(ctx, c.id)
}

// Remove force removes the container and its anonymous volumes. It returns nil if the container no
// longer exists, so it is safe to call more than once.
func (c *Container) Remove(ctx context.Context) error {
	return c.manager.removeContainer(ctx, c.id)
}

// waitExecExit returns the exit code of an exec process. The output stream can end before Docker
// records the exit, so it waits until the process is no longer running.
func (c *Container) waitExecExit(ctx context.Context, execID string) (int, error) {
	ticker := time.NewTicker(execPollInterval)
	defer ticker.Stop()
	for {
		inspectResult, err := c.manager.dockerClient.ExecInspect(ctx, execID, client.ExecInspectOptions{})
		if err != nil {
			return 0, fmt.Errorf("exec inspect: %w", err)
		}
		if !inspectResult.Running {
			return inspectResult.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("exec: %w", context.Cause(ctx))
		case <-ticker.C:
		}
	}
}

// waitForExit blocks until the container exits or ctx is done. It returns an error that describes
// the exit, or nil when ctx is done or Docker cannot watch the container.
func (c *Container) waitForExit(ctx context.Context) error {
	waitResult := c.manager.dockerClient.ContainerWait(ctx, c.id, client.ContainerWaitOptions{
		Condition: container.WaitConditionNotRunning,
	})
	select {
	case response := <-waitResult.Result:
		return c.manager.exitError(ctx, c.id, response.StatusCode)
	case err := <-waitResult.Error:
		if errdefs.IsNotFound(err) && ctx.Err() == nil {
			return errors.New("container no longer exists")
		}
		return nil
	}
}
