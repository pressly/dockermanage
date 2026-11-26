package dockermanage

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"maps"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/pressly/dockermanage/internal/dockerops"
)

const (
	// cleanupTimeout limits how long Start waits to remove a container after a failure.
	cleanupTimeout = 30 * time.Second

	// logTailTimeout limits how long an error message waits to read the container log.
	logTailTimeout = 5 * time.Second

	// logTailLines is the number of log lines in an error message about an exited container.
	logTailLines = 20
)

// Manager starts Docker containers and tracks the containers it started. It is safe for
// concurrent use.
type Manager struct {
	dockerClient *client.Client
	ownsClient   bool
	logger       *slog.Logger
	sessionID    string
	// remoteHost is the host name of a remote Docker daemon, or empty for a local daemon.
	remoteHost string
}

// New creates a new [Manager].
//
// By default, it uses a Docker client configured from the environment (DOCKER_HOST and related
// variables). Use [WithClient] to provide your own client. For a remote Docker daemon, see
// [WithHostIP].
func New(options ...ManagerOption) (*Manager, error) {
	cfg := &managerConfig{}
	for _, option := range options {
		if option == nil {
			return nil, errors.New("option must not be nil")
		}
		if err := option.applyManager(cfg); err != nil {
			return nil, err
		}
	}
	logger := cfg.logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	dockerClient := cfg.dockerClient
	ownsClient := false
	if dockerClient == nil {
		var err error
		dockerClient, err = client.New(client.FromEnv)
		if err != nil {
			return nil, fmt.Errorf("create docker client: %w", err)
		}
		ownsClient = true
	}
	sessionID := strings.ToLower(rand.Text())
	return &Manager{
		dockerClient: dockerClient,
		ownsClient:   ownsClient,
		logger: logger.With(
			slog.String("logger", "dockermanage"),
			slog.String("session", sessionID),
		),
		sessionID:  sessionID,
		remoteHost: remoteDaemonHost(dockerClient.DaemonHost()),
	}, nil
}

// Start pulls the image if it is not present, then creates and starts a container. If Start fails
// after it creates the container, it removes the container.
//
// Start pulls without registry credentials. For a private image, pull it first (for example, with
// docker pull).
func (m *Manager) Start(ctx context.Context, image string, options ...StartOption) (_ *Container, retErr error) {
	image = strings.TrimSpace(image)
	if image == "" {
		return nil, errors.New("image must not be empty")
	}
	cfg := defaultConfig()
	for _, option := range options {
		if option == nil {
			return nil, errors.New("option must not be nil")
		}
		if err := option.apply(cfg); err != nil {
			return nil, err
		}
	}
	if err := m.pullImageIfNotExists(ctx, image, cfg.pullProgress); err != nil {
		return nil, fmt.Errorf("image %s: %w", image, err)
	}

	exposedPorts := network.PortSet{}
	portBindings := network.PortMap{}
	for containerPort, hostPort := range cfg.ports {
		dockerPort, ok := network.PortFrom(uint16(containerPort), network.TCP)
		if !ok {
			return nil, fmt.Errorf("invalid container port: %d", containerPort)
		}
		portBinding := network.PortBinding{HostIP: cfg.hostIP}
		if hostPort > 0 {
			portBinding.HostPort = strconv.Itoa(hostPort)
		}
		exposedPorts[dockerPort] = struct{}{}
		portBindings[dockerPort] = []network.PortBinding{portBinding}
	}
	labels := maps.Clone(cfg.labels)
	labels[dockerops.SessionLabelKey] = m.sessionID

	createResult, err := m.dockerClient.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: cfg.name,
		Config: &container.Config{
			Image:        image,
			Entrypoint:   cfg.entrypoint,
			Cmd:          cfg.cmd,
			Env:          cfg.envVars,
			StopTimeout:  cfg.stopTimeout,
			ExposedPorts: exposedPorts,
			Labels:       labels,
		},
		HostConfig: &container.HostConfig{
			PortBindings: portBindings,
			AutoRemove:   cfg.autoRemove,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create container: %w", err)
	}
	containerID := createResult.ID
	defer func() {
		if retErr == nil {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		retErr = errors.Join(retErr, m.removeContainer(cleanupCtx, containerID))
	}()

	if _, err := m.dockerClient.ContainerStart(ctx, containerID, client.ContainerStartOptions{}); err != nil {
		return nil, fmt.Errorf("start container: %w", err)
	}

	hostPorts := make(map[int]int, len(cfg.ports))
	if len(cfg.ports) > 0 {
		inspectResult, err := m.dockerClient.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(err) && cfg.autoRemove {
			return nil, errors.New("container exited and Docker removed it (auto-remove), so its log is gone")
		}
		if err != nil {
			return nil, fmt.Errorf("inspect container for ports: %w", err)
		}
		// Docker clears the ports of a container that has exited, so report the exit first.
		if state := inspectResult.Container.State; state != nil && !state.Running && !state.Restarting {
			return nil, m.exitError(ctx, containerID, int64(state.ExitCode))
		}
		for containerPort := range cfg.ports {
			hostPort, err := resolveBoundPort(inspectResult.Container, containerPort)
			if err != nil {
				return nil, fmt.Errorf("resolve host port: %w", err)
			}
			hostPorts[containerPort] = hostPort
		}
	}

	m.logger.DebugContext(
		ctx,
		"docker container started",
		slog.String("container_id", containerID),
		slog.String("image", image),
		slog.Any("ports", hostPorts),
	)
	startedContainer := &Container{
		manager:   m,
		id:        containerID,
		image:     image,
		host:      connectHost(cfg.hostIP, m.remoteHost),
		hostPorts: hostPorts,
		labels:    labels,
	}
	startedContainer.waitExit = startedContainer.waitForExit
	startedContainer.readLogTail = func(ctx context.Context) string {
		return m.logTail(ctx, containerID)
	}
	return startedContainer, nil
}

// ListAll returns the IDs of all containers that this Manager started, including stopped ones.
func (m *Manager) ListAll(ctx context.Context) ([]string, error) {
	listResult, err := m.dockerClient.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: client.Filters{}.Add("label", dockerops.SessionLabelKey+"="+m.sessionID),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	containerIDs := make([]string, 0, len(listResult.Items))
	for _, item := range listResult.Items {
		containerIDs = append(containerIDs, item.ID)
	}
	return containerIDs, nil
}

// StopAll stops all containers that this Manager started.
func (m *Manager) StopAll(ctx context.Context) error {
	containerIDs, err := m.ListAll(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, containerID := range containerIDs {
		errs = append(errs, m.stopContainer(ctx, containerID))
	}
	return errors.Join(errs...)
}

// RemoveAll removes all containers that this Manager started, with their anonymous volumes.
// Running containers are force removed.
func (m *Manager) RemoveAll(ctx context.Context) error {
	containerIDs, err := m.ListAll(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, containerID := range containerIDs {
		errs = append(errs, m.removeContainer(ctx, containerID))
	}
	return errors.Join(errs...)
}

// Close closes the Docker client if the Manager created it. It does not stop or remove containers;
// call [Manager.RemoveAll] first for that. A client passed with [WithClient] is not closed.
func (m *Manager) Close() error {
	if !m.ownsClient {
		return nil
	}
	return m.dockerClient.Close()
}

func (m *Manager) stopContainer(ctx context.Context, containerID string) error {
	_, err := m.dockerClient.ContainerStop(ctx, containerID, client.ContainerStopOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stop container %s: %w", containerID, err)
	}
	m.logger.DebugContext(ctx, "docker container stopped", slog.String("container_id", containerID))
	return nil
}

// removeContainer force removes a container and its anonymous volumes. A container that does not
// exist is not an error, so that removal is safe to call more than once and works with
// auto-removed containers.
func (m *Manager) removeContainer(ctx context.Context, containerID string) error {
	if err := dockerops.RemoveContainer(ctx, m.dockerClient, containerID); err != nil {
		return err
	}
	m.logger.DebugContext(ctx, "docker container removed", slog.String("container_id", containerID))
	return nil
}

// exitError describes a container that has exited, with the last lines of its log.
func (m *Manager) exitError(ctx context.Context, containerID string, exitCode int64) error {
	message := fmt.Sprintf("container exited with code %d", exitCode)
	if logTail := m.logTail(ctx, containerID); logTail != "" {
		message += "; last log lines:\n" + logTail
	}
	return errors.New(message)
}

// logTail returns the last lines of the container log, or an empty string if it cannot read them.
// It uses its own short timeout, so that it works after ctx is done.
func (m *Manager) logTail(ctx context.Context, containerID string) string {
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logTailTimeout)
	defer cancel()
	logsResult, err := m.dockerClient.ContainerLogs(logCtx, containerID, client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Tail:       strconv.Itoa(logTailLines),
	})
	if err != nil {
		return ""
	}
	defer logsResult.Close()
	var output bytes.Buffer
	if _, err := stdcopy.StdCopy(&output, &output, logsResult); err != nil {
		return ""
	}
	return strings.TrimSpace(output.String())
}

func (m *Manager) pullImageIfNotExists(ctx context.Context, image string, progressWriter io.Writer) (retErr error) {
	if _, err := m.dockerClient.ImageInspect(ctx, image); err == nil {
		return nil
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("inspect: %w", err)
	}
	pullResponse, err := m.dockerClient.ImagePull(ctx, image, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, pullResponse.Close())
	}()
	return copyPullOutput(pullResponse.JSONMessages(ctx), progressWriter)
}

// copyPullOutput writes image pull status messages as text lines. Docker reports some pull
// failures inside the stream of a successful response, so it returns an error for those.
func copyPullOutput(messages iter.Seq2[jsonstream.Message, error], progressWriter io.Writer) error {
	for message, err := range messages {
		if err != nil {
			return fmt.Errorf("pull: read output: %w", err)
		}
		if message.Error != nil {
			return fmt.Errorf("pull: %w", message.Error)
		}
		if message.Status == "" {
			continue
		}
		line := message.Status
		if message.ID != "" {
			line = message.ID + ": " + line
		}
		if _, err := io.WriteString(progressWriter, line+"\n"); err != nil {
			return fmt.Errorf("pull: write output: %w", err)
		}
	}
	return nil
}

func resolveBoundPort(inspectResponse container.InspectResponse, containerPort int) (int, error) {
	if inspectResponse.NetworkSettings == nil {
		return 0, errors.New("container network settings are missing")
	}
	dockerPort, ok := network.PortFrom(uint16(containerPort), network.TCP)
	if !ok {
		return 0, fmt.Errorf("invalid container port: %d", containerPort)
	}
	for _, binding := range inspectResponse.NetworkSettings.Ports[dockerPort] {
		if binding.HostPort == "" {
			continue
		}
		hostPort, err := strconv.Atoi(binding.HostPort)
		if err != nil {
			return 0, fmt.Errorf("parse host port %q: %w", binding.HostPort, err)
		}
		return hostPort, nil
	}
	return 0, fmt.Errorf("no host port found for container port %d", containerPort)
}

// remoteDaemonHost returns the host name of a remote Docker daemon, for example "docker" for
// DOCKER_HOST=tcp://docker:2375. It returns an empty string for a local daemon, and for a client
// with a custom connection (such as SSH), whose daemon host is not a reachable address.
func remoteDaemonHost(daemonHost string) string {
	daemonURL, err := url.Parse(daemonHost)
	if err != nil {
		return ""
	}
	// Only DOCKER_HOST=tcp:// names a host that is also reachable for container ports. A client with
	// a custom connection, such as SSH through docker/cli connhelper, uses a placeholder http:// host.
	if daemonURL.Scheme != "tcp" {
		return ""
	}
	hostname := daemonURL.Hostname()
	if hostname == "" || hostname == "localhost" {
		return ""
	}
	if addr, err := netip.ParseAddr(hostname); err == nil && addr.IsLoopback() {
		return ""
	}
	return hostname
}

// connectHost returns a host that a client can connect to. A specific bind address is used as is.
// An unspecified bind address (0.0.0.0 or ::) listens on all interfaces, so the remote daemon host
// or the local loopback address reaches it.
func connectHost(bindIP netip.Addr, remoteHost string) string {
	if !bindIP.IsUnspecified() {
		return bindIP.String()
	}
	if remoteHost != "" {
		return remoteHost
	}
	if bindIP.Is6() {
		return netip.IPv6Loopback().String()
	}
	return "127.0.0.1"
}
