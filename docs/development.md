# Development

The repository has two Go modules, released together with the same version:

- `github.com/pressly/dockermanage` (the library, at the root)
- `github.com/pressly/dockermanage/cmd/dockermanage` (the command)

`go.work` at the root builds the command against the library in this repository, so changes to both work without extra steps.

```sh
make test     # test both modules (the Docker tests need Docker)
make lint     # go vet and golangci-lint for both modules
make tidy     # go mod tidy for both modules
```

## Release

1. In `CHANGELOG.md`, rename `## [Unreleased]` to the new version, for example `## [v0.1.0] - 2026-11-27`, and add a new empty `## [Unreleased]` above it.
2. Run `make release VERSION=v0.1.0` on a pushed commit whose CI passed; the script checks this with `gh`. It pins the command to the same library version, commits `chore: release v0.1.0 [skip ci]`, and tags `v0.1.0` and `cmd/dockermanage/v0.1.0` on that commit.
3. Push the commit and both tags in one step, as the script prints: `git push --atomic origin main v0.1.0 cmd/dockermanage/v0.1.0`.

CI does not run on the release commit. It would fetch the new version before the module proxy and the checksum database have it.
