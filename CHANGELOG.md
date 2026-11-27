# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [v0.2.0] - 2026-11-27

### Added

- `Healthy` readiness check, which waits until the `HEALTHCHECK` of the image reports the container as healthy

## [v0.1.1] - 2026-11-27

### Fixed

- Update Go dependencies, including the OpenTelemetry modules that the Docker client uses (v1.47.0), for a security fix in `go.opentelemetry.io/otel/trace`

## [v0.1.0] - 2026-11-27

### Added

- First release. The code comes from `github.com/pressly/goose/v3/pkg/dockermanage`, with a new API
- `Manager` and `Container` to start, wait for, run commands in, stop, and remove containers
- Cleanup that removes only the containers of the same `Manager`, with their anonymous volumes
- `postgres` package that starts PostgreSQL and waits until it accepts connections
- `dockermanage` command to list and remove containers left behind after a crash. It is a separate module (`github.com/pressly/dockermanage/cmd/dockermanage`) and requires Go 1.27

[Unreleased]: https://github.com/pressly/dockermanage/compare/v0.2.0...HEAD
[v0.2.0]: https://github.com/pressly/dockermanage/compare/v0.1.1...v0.2.0
[v0.1.1]: https://github.com/pressly/dockermanage/compare/v0.1.0...v0.1.1
[v0.1.0]: https://github.com/pressly/dockermanage/releases/tag/v0.1.0
