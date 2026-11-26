package dockermanage

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/client"
	"github.com/pressly/dockermanage/internal/dockerops"
)

const (
	// DefaultHostIP is the default host IP that container ports are bound to.
	DefaultHostIP = "127.0.0.1"

	// ManagedLabelKey marks containers created by this package. The value indicates the container
	// type (for example, "postgres"). Presence of the key means the container is managed.
	ManagedLabelKey = dockerops.ManagedLabelKey
)

// defaultHostIP is [DefaultHostIP] as an address.
var defaultHostIP = netip.MustParseAddr(DefaultHostIP)

// ManagerOption configures [New].
type ManagerOption interface {
	applyManager(*managerConfig) error
}

type managerOptionFunc func(*managerConfig) error

func (f managerOptionFunc) applyManager(cfg *managerConfig) error {
	return f(cfg)
}

type managerConfig struct {
	logger       *slog.Logger
	dockerClient *client.Client
}

// WithLogger sets the logger. The Manager logs at debug level. By default, it does not log.
func WithLogger(logger *slog.Logger) ManagerOption {
	return managerOptionFunc(func(cfg *managerConfig) error {
		if logger == nil {
			return errors.New("logger must not be nil")
		}
		cfg.logger = logger
		return nil
	})
}

// WithClient sets the Docker client, for example to set a custom transport or API version. The
// caller owns the client: [Manager.Close] does not close it.
//
// For a remote Docker daemon, see [WithHostIP].
func WithClient(dockerClient *client.Client) ManagerOption {
	return managerOptionFunc(func(cfg *managerConfig) error {
		if dockerClient == nil {
			return errors.New("docker client must not be nil")
		}
		cfg.dockerClient = dockerClient
		return nil
	})
}

// StartOption configures [Manager.Start]. Options do not change after they are created, so you can
// share them between goroutines. [WithEnv] is also a StartOption.
type StartOption interface {
	apply(*config) error
}

type optionFunc func(*config) error

func (f optionFunc) apply(cfg *config) error {
	return f(cfg)
}

type config struct {
	name         string
	entrypoint   []string
	cmd          []string
	ports        map[int]int // container port to host port; 0 means Docker picks the host port
	hostIP       netip.Addr
	envVars      []string
	autoRemove   bool
	stopTimeout  *int // seconds; nil means the Docker default (10s)
	pullProgress io.Writer
	labels       map[string]string
}

func defaultConfig() *config {
	return &config{
		ports:        map[int]int{},
		hostIP:       defaultHostIP,
		pullProgress: io.Discard,
		labels: map[string]string{
			ManagedLabelKey: "",
		},
	}
}

// WithName sets the container name.
func WithName(name string) StartOption {
	trimmedName := strings.TrimSpace(name)
	return optionFunc(func(cfg *config) error {
		if trimmedName == "" {
			return errors.New("container name must not be empty")
		}
		cfg.name = trimmedName
		return nil
	})
}

// WithCmd sets the command and arguments that the container runs, in place of the image default
// (CMD).
func WithCmd(cmd ...string) StartOption {
	clonedCmd := slices.Clone(cmd)
	return optionFunc(func(cfg *config) error {
		if len(clonedCmd) == 0 {
			return errors.New("cmd must not be empty")
		}
		cfg.cmd = slices.Clone(clonedCmd)
		return nil
	})
}

// WithEntrypoint sets the program that the container runs, in place of the image default
// (ENTRYPOINT), like docker run --entrypoint. Docker does not pass the image default CMD to a
// replaced entrypoint; use [WithCmd] to pass arguments.
func WithEntrypoint(entrypoint ...string) StartOption {
	clonedEntrypoint := slices.Clone(entrypoint)
	return optionFunc(func(cfg *config) error {
		if len(clonedEntrypoint) == 0 {
			return errors.New("entrypoint must not be empty")
		}
		cfg.entrypoint = slices.Clone(clonedEntrypoint)
		return nil
	})
}

// WithPort publishes a TCP container port on a host port that Docker picks. Use [Container.Addr]
// to get the address. Use it once for each port to publish.
func WithPort(containerPort int) StartOption {
	return optionFunc(func(cfg *config) error {
		if err := validatePort("container", containerPort); err != nil {
			return err
		}
		cfg.ports[containerPort] = 0
		return nil
	})
}

// WithPortBinding publishes a TCP container port on a fixed host port.
func WithPortBinding(containerPort, hostPort int) StartOption {
	return optionFunc(func(cfg *config) error {
		if err := validatePort("container", containerPort); err != nil {
			return err
		}
		if err := validatePort("host", hostPort); err != nil {
			return err
		}
		cfg.ports[containerPort] = hostPort
		return nil
	})
}

// WithHostIP sets the host IP address that container ports are bound to. Defaults to
// [DefaultHostIP].
//
// For a remote Docker daemon (DOCKER_HOST=tcp://host:port, for example Docker-in-Docker in CI),
// ports bound to 127.0.0.1 are not reachable. Use "0.0.0.0"; [Container.Addr] then returns the
// daemon host name. For a client with a custom connection, such as SSH through [WithClient], bind a
// specific IP address that you can reach; Addr returns that address.
func WithHostIP(hostIP string) StartOption {
	addr, parseErr := netip.ParseAddr(strings.TrimSpace(hostIP))
	return optionFunc(func(cfg *config) error {
		if parseErr != nil {
			return fmt.Errorf("invalid host IP: %w", parseErr)
		}
		cfg.hostIP = addr
		return nil
	})
}

// ExecOption configures [Container.Exec]. [WithEnv] is also an ExecOption.
type ExecOption interface {
	applyExec(*execConfig) error
}

type execOptionFunc func(*execConfig) error

func (f execOptionFunc) applyExec(cfg *execConfig) error {
	return f(cfg)
}

type execConfig struct {
	envVars []string
	stdout  io.Writer
	stderr  io.Writer
}

// EnvOption is an option for both [Manager.Start] and [Container.Exec].
type EnvOption interface {
	StartOption
	ExecOption
}

type envOption struct {
	key   string
	value string
}

// WithEnv adds one environment variable to a container ([Manager.Start]) or to a command
// ([Container.Exec]). Use it once for each variable.
func WithEnv(key, value string) EnvOption {
	return &envOption{key: strings.TrimSpace(key), value: value}
}

func (o *envOption) apply(cfg *config) error {
	envVar, err := o.envVar()
	if err != nil {
		return err
	}
	cfg.envVars = append(cfg.envVars, envVar)
	return nil
}

func (o *envOption) applyExec(cfg *execConfig) error {
	envVar, err := o.envVar()
	if err != nil {
		return err
	}
	cfg.envVars = append(cfg.envVars, envVar)
	return nil
}

func (o *envOption) envVar() (string, error) {
	if o.key == "" {
		return "", errors.New("env key must not be empty")
	}
	if strings.Contains(o.key, "=") {
		return "", fmt.Errorf("env key must not contain '=': %s", o.key)
	}
	return o.key + "=" + o.value, nil
}

// WithStdout sets where [Container.Exec] writes the standard output of the command. By default,
// it is discarded.
func WithStdout(writer io.Writer) ExecOption {
	return execOptionFunc(func(cfg *execConfig) error {
		if writer == nil {
			return errors.New("stdout writer must not be nil")
		}
		cfg.stdout = writer
		return nil
	})
}

// WithStderr sets where [Container.Exec] writes the standard error of the command. By default, it
// is discarded.
func WithStderr(writer io.Writer) ExecOption {
	return execOptionFunc(func(cfg *execConfig) error {
		if writer == nil {
			return errors.New("stderr writer must not be nil")
		}
		cfg.stderr = writer
		return nil
	})
}

// WithAutoRemove makes Docker remove the container when it stops.
func WithAutoRemove() StartOption {
	return optionFunc(func(cfg *config) error {
		cfg.autoRemove = true
		return nil
	})
}

// WithStopTimeout sets how long Docker waits for the container to exit after a stop request
// before it kills the container. It applies to [Container.Stop], [Manager.StopAll], and docker
// stop. Docker uses whole seconds, so the value is rounded up. Zero kills the container at once.
// The Docker default is 10s.
func WithStopTimeout(timeout time.Duration) StartOption {
	seconds := int((timeout + time.Second - 1) / time.Second)
	return optionFunc(func(cfg *config) error {
		if timeout < 0 {
			return fmt.Errorf("stop timeout must not be negative: %v", timeout)
		}
		cfg.stopTimeout = &seconds
		return nil
	})
}

// WithPullProgress sets where image pull status is written, as one text line for each status
// message (for example, "Pull complete"). By default, it is discarded.
func WithPullProgress(writer io.Writer) StartOption {
	return optionFunc(func(cfg *config) error {
		if writer == nil {
			return errors.New("pull progress writer must not be nil")
		}
		cfg.pullProgress = writer
		return nil
	})
}

// WithLabel sets one container label. Use it once for each label.
func WithLabel(key, value string) StartOption {
	trimmedKey := strings.TrimSpace(key)
	return optionFunc(func(cfg *config) error {
		if trimmedKey == "" {
			return errors.New("label key must not be empty")
		}
		cfg.labels[trimmedKey] = value
		return nil
	})
}

func validatePort(kind string, port int) error {
	if port <= 0 || port > 65535 {
		return fmt.Errorf("%s port must be in range 1-65535: %d", kind, port)
	}
	return nil
}

// WaitOption configures [Container.WaitReady].
type WaitOption interface {
	applyWait(*waitConfig) error
}

type waitOptionFunc func(*waitConfig) error

func (f waitOptionFunc) applyWait(cfg *waitConfig) error {
	return f(cfg)
}

type waitConfig struct {
	interval time.Duration
}

// WithPollInterval sets the time between readiness checks in [Container.WaitReady]. Defaults to
// 500ms.
func WithPollInterval(interval time.Duration) WaitOption {
	return waitOptionFunc(func(cfg *waitConfig) error {
		if interval <= 0 {
			return fmt.Errorf("interval must be positive: %v", interval)
		}
		cfg.interval = interval
		return nil
	})
}
