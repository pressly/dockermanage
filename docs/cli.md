# Cleanup command

If a program stops before it cleans up (for example, after a crash), its containers keep running. The `dockermanage` command lists and removes them.

```sh
go install github.com/pressly/dockermanage/cmd/dockermanage@latest

dockermanage ls          # list all containers that dockermanage started
dockermanage rm --all    # remove all of them, with their anonymous volumes
```

`rm --all` removes the containers of every program that uses dockermanage on that Docker host, including programs that are still running.

The command reads `DOCKER_HOST` and the related environment variables. It is a separate module with the same version as the library, so the library does not depend on its CLI packages. It requires Go 1.27 or newer.
