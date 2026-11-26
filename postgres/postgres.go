// Package postgres starts PostgreSQL containers with [dockermanage].
package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pressly/dockermanage"
)

const (
	// DefaultImage is the default PostgreSQL image.
	DefaultImage = "postgres:18-alpine"

	// DefaultDatabase is the default PostgreSQL database name.
	DefaultDatabase = "testdb"

	// DefaultUser is the default PostgreSQL user.
	DefaultUser = "postgres"

	// DefaultPassword is the default PostgreSQL password.
	DefaultPassword = "password1"

	// ContainerPort is the PostgreSQL port inside the container.
	ContainerPort = 5432

	// cleanupTimeout limits how long Start waits to remove a container after a failure.
	cleanupTimeout = 30 * time.Second
)

// StartOption configures [Start].
type StartOption interface {
	apply(*config) error
}

type optionFunc func(*config) error

func (f optionFunc) apply(cfg *config) error {
	return f(cfg)
}

type config struct {
	image    string
	database string
	user     string
	password string
	// portOption and hostIPOption are passed to [dockermanage.Manager.Start], which validates them.
	portOption   dockermanage.StartOption
	hostIPOption dockermanage.StartOption
	// labelOptions are passed to [dockermanage.Manager.Start], which validates them.
	labelOptions []dockermanage.StartOption
	readiness    dockermanage.ReadinessFunc
}

func defaultConfig() *config {
	return &config{
		image:      DefaultImage,
		database:   DefaultDatabase,
		user:       DefaultUser,
		password:   DefaultPassword,
		portOption: dockermanage.WithPort(ContainerPort),
		labelOptions: []dockermanage.StartOption{
			dockermanage.WithLabel(dockermanage.ManagedLabelKey, "postgres"),
		},
	}
}

// WithImage sets the PostgreSQL image.
func WithImage(image string) StartOption {
	return optionFunc(func(cfg *config) error {
		cfg.image = image
		return nil
	})
}

// WithDatabase sets the database name.
func WithDatabase(database string) StartOption {
	trimmedDatabase := strings.TrimSpace(database)
	return optionFunc(func(cfg *config) error {
		if trimmedDatabase == "" {
			return errors.New("database must not be empty")
		}
		cfg.database = trimmedDatabase
		return nil
	})
}

// WithUser sets the database user.
func WithUser(user string) StartOption {
	trimmedUser := strings.TrimSpace(user)
	return optionFunc(func(cfg *config) error {
		if trimmedUser == "" {
			return errors.New("user must not be empty")
		}
		cfg.user = trimmedUser
		return nil
	})
}

// WithPassword sets the database user password.
func WithPassword(password string) StartOption {
	return optionFunc(func(cfg *config) error {
		if password == "" {
			return errors.New("password must not be empty")
		}
		// The image passes the password to initdb in a file, and initdb reads only its first line.
		if strings.ContainsAny(password, "\r\n") {
			return errors.New("password must not contain a line break")
		}
		cfg.password = password
		return nil
	})
}

// WithHostPort sets a fixed host port. If unset, Docker picks one.
func WithHostPort(port int) StartOption {
	return optionFunc(func(cfg *config) error {
		cfg.portOption = dockermanage.WithPortBinding(ContainerPort, port)
		return nil
	})
}

// WithHostIP sets the host IP address that the PostgreSQL port is bound to. Defaults to
// [dockermanage.DefaultHostIP]. For a remote Docker daemon, use "0.0.0.0".
func WithHostIP(hostIP string) StartOption {
	return optionFunc(func(cfg *config) error {
		cfg.hostIPOption = dockermanage.WithHostIP(hostIP)
		return nil
	})
}

// WithReadiness replaces the check that [Start] uses to wait until PostgreSQL is ready. By default,
// Start runs pg_isready inside the container. Use it for an image that does not include
// pg_isready, for example with a check that connects with your driver.
func WithReadiness(readiness dockermanage.ReadinessFunc) StartOption {
	return optionFunc(func(cfg *config) error {
		if readiness == nil {
			return errors.New("readiness function must not be nil")
		}
		cfg.readiness = readiness
		return nil
	})
}

// WithLabel sets one container label. Use it once for each label.
func WithLabel(key, value string) StartOption {
	return optionFunc(func(cfg *config) error {
		cfg.labelOptions = append(cfg.labelOptions, dockermanage.WithLabel(key, value))
		return nil
	})
}

// Instance is a running PostgreSQL container. Use [Instance.URL] to connect, and
// [Instance.Container] to stop or remove the container, or to run commands in it.
type Instance struct {
	container *dockermanage.Container
	addr      string
	database  string
	user      string
	password  string
}

// Container returns the PostgreSQL container.
func (i *Instance) Container() *dockermanage.Container {
	return i.container
}

// Database returns the database name.
func (i *Instance) Database() string {
	return i.database
}

// User returns the database user.
func (i *Instance) User() string {
	return i.user
}

// Password returns the database user password.
func (i *Instance) Password() string {
	return i.password
}

// URL returns a connection URL, for example
// postgres://postgres:password1@127.0.0.1:54321/testdb?sslmode=disable. Go drivers (pgx, lib/pq),
// psql, and tools that read DATABASE_URL accept it. Special characters in values are escaped.
func (i *Instance) URL() string {
	return connectionURL(i.addr, i.user, i.password, i.database)
}

func connectionURL(addr, user, password, database string) string {
	connURL := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     addr,
		Path:     "/" + database,
		RawPath:  "/" + url.PathEscape(database),
		RawQuery: "sslmode=disable",
	}
	return connURL.String()
}

// Start starts a PostgreSQL container and waits until it accepts connections. It waits until the
// ctx deadline, or for 30s after the container starts if ctx has no deadline; the ctx deadline also
// covers the image pull. If Start fails after it creates the container, it removes the container.
func Start(ctx context.Context, manager *dockermanage.Manager, options ...StartOption) (_ *Instance, retErr error) {
	if manager == nil {
		return nil, errors.New("manager must not be nil")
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

	startOptions := []dockermanage.StartOption{
		cfg.portOption,
		dockermanage.WithEnv("POSTGRES_DB", cfg.database),
		dockermanage.WithEnv("POSTGRES_USER", cfg.user),
		dockermanage.WithEnv("POSTGRES_PASSWORD", cfg.password),
	}
	if cfg.hostIPOption != nil {
		startOptions = append(startOptions, cfg.hostIPOption)
	}
	startOptions = append(startOptions, cfg.labelOptions...)
	container, err := manager.Start(ctx, cfg.image, startOptions...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr == nil {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		retErr = errors.Join(retErr, container.Remove(cleanupCtx))
	}()

	readiness := cfg.readiness
	if readiness == nil {
		readiness = pgIsReady(cfg.user, cfg.database)
	}
	if err := container.WaitReady(ctx, readiness); err != nil {
		return nil, fmt.Errorf("wait for postgres readiness: %w", err)
	}
	addr, err := container.Addr(ContainerPort)
	if err != nil {
		return nil, err
	}
	return &Instance{
		container: container,
		addr:      addr,
		database:  cfg.database,
		user:      cfg.user,
		password:  cfg.password,
	}, nil
}

// pgIsReady runs pg_isready inside the container. It connects over TCP on purpose: during first-time
// setup, the image runs a temporary server that only listens on a Unix socket, and on the host
// side, Docker can accept a TCP connection before PostgreSQL listens.
func pgIsReady(user, database string) dockermanage.ReadinessFunc {
	return func(ctx context.Context, container *dockermanage.Container) error {
		var output bytes.Buffer
		result, err := container.Exec(
			ctx,
			[]string{
				"pg_isready",
				"-h", "127.0.0.1",
				"-p", strconv.Itoa(ContainerPort),
				"-U", user,
				"-d", database,
			},
			dockermanage.WithStdout(&output),
			dockermanage.WithStderr(&output),
		)
		if err != nil {
			return err
		}
		if result.ExitCode != 0 {
			return fmt.Errorf("pg_isready exit code %d: %s", result.ExitCode, strings.TrimSpace(output.String()))
		}
		return nil
	}
}
