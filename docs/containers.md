# Containers

`dockermanage.New(options...)` returns a `Manager`. `Manager.Start(ctx, image, options...)` pulls the image if it is not present, starts a container, and returns a `Container`.

## Manager options

| Option | Default | Description |
|---|---|---|
| `WithClient` | from `DOCKER_HOST` | The Docker client. `Manager.Close` does not close a client that you pass. |
| `WithLogger` | no logs | A `*slog.Logger`. The Manager logs at debug level. |

`New` does not read Docker CLI contexts. If you use a context (for example, with Colima), set `DOCKER_HOST`.

## Start options

| Option | Description |
|---|---|
| `WithPort(port)` | Publish a TCP port on a host port that Docker picks. |
| `WithPortBinding(port, hostPort)` | Publish a TCP port on a fixed host port. |
| `WithHostIP(ip)` | The host IP that ports bind to. Default `127.0.0.1`. |
| `WithEnv(key, value)` | An environment variable. Also works with `Exec`. |
| `WithCmd(args...)` | The command, in place of the image `CMD`. |
| `WithEntrypoint(args...)` | The entrypoint, in place of the image `ENTRYPOINT`. Docker does not pass the image `CMD` to it. |
| `WithName(name)` | The container name. |
| `WithLabel(key, value)` | A container label. |
| `WithStopTimeout(d)` | How long `Stop` waits before Docker kills the container. Default 10s. |
| `WithAutoRemove()` | Docker removes the container when it stops. |
| `WithPullProgress(w)` | Where pull status lines go. Default: discarded. |

Use an option once for each port, variable, or label. A nil option or a nil argument is an error.

`Start` pulls without registry credentials. Pull a private image first, for example with `docker pull`.

## Using a container

```go
err := c.WaitReady(ctx, func(ctx context.Context, c *dockermanage.Container) error {
	addr, err := c.Addr(6379)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return err
	}
	return conn.Close()
})
```

- `WaitReady` calls your check until it returns nil, every 500ms (`WithPollInterval`). It stops at the `ctx` deadline, or after 30s if `ctx` has none. If the container exits, it stops at once. The error has the exit code and the last lines of the container log.
- For an image that defines a `HEALTHCHECK`, use `c.WaitReady(ctx, dockermanage.Healthy)`. It waits until Docker reports the container as healthy, and fails at once if the container has no health check.
- `Exec(ctx, cmd, options...)` runs a command in the container. Use `WithStdout`, `WithStderr`, and `WithEnv`. A non-zero exit code is in the result, not an error.
- `Stop` stops the container. `Remove` removes it and its anonymous volumes, and is safe to call more than once.

## Cleanup

`Manager.RemoveAll` removes every container that the same Manager started, and nothing else. `StopAll` and `ListAll` work the same way. To remove containers that a crashed program left behind, see the [cleanup command](cli.md).

## Remote Docker

With `DOCKER_HOST=tcp://host:port` (for example, Docker-in-Docker in CI), ports bound to `127.0.0.1` are not reachable. Use `WithHostIP("0.0.0.0")`, and `Addr` returns the daemon host name.

For a client with a custom connection, such as SSH through `WithClient`, bind an IP that you can reach with `WithHostIP`. `Addr` returns that IP.
