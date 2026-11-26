# PostgreSQL

`postgres.Start(ctx, manager, options...)` starts PostgreSQL and returns when it accepts connections.

```go
instance, err := postgres.Start(ctx, m)
if err != nil {
	return err
}
defer instance.Container().Remove(context.WithoutCancel(ctx))

db, err := sql.Open("pgx", instance.URL()) // postgres://postgres:password1@127.0.0.1:54321/testdb?sslmode=disable
```

`URL()` escapes special characters. Go drivers, `psql`, and tools that read `DATABASE_URL` accept it.

## Options

| Option | Default |
|---|---|
| `WithImage` | `postgres:18-alpine` |
| `WithDatabase` | `testdb` |
| `WithUser` | `postgres` |
| `WithPassword` | `password1` |
| `WithHostPort` | Docker picks a port |
| `WithHostIP` | `127.0.0.1`. Use `0.0.0.0` for a remote Docker daemon. |
| `WithLabel` | none |
| `WithReadiness` | `pg_isready` inside the container |

## Readiness

`Start` runs `pg_isready` inside the container, so the host needs no PostgreSQL tools. It waits until the `ctx` deadline, or for 30s after the container starts if `ctx` has none. The `ctx` deadline also covers the image pull. If `Start` fails, it removes the container.

For an image without `pg_isready`, pass your own check with `WithReadiness`, for example one that connects with your driver and `Container.Addr(postgres.ContainerPort)`.
