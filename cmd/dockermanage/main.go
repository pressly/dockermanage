// Command dockermanage lists and removes the containers that the dockermanage library started, for
// example after a program stopped before it could clean up.
//
// Usage:
//
//	dockermanage ls          list all containers that dockermanage started
//	dockermanage rm --all    remove all of them, with their anonymous volumes
//
// It uses DOCKER_HOST and the related environment variables to connect to Docker.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/pressly/cli"
	"github.com/pressly/cli/graceful"
	"github.com/pressly/dockermanage/internal/dockerops"
)

// managedFilter matches every container that the dockermanage library started, from any program.
var managedFilter = client.Filters{}.Add("label", dockerops.ManagedLabelKey)

func main() {
	// graceful cancels ctx on the first SIGINT or SIGTERM, exits at once on the second, and prints
	// the error and exits with code 1 if run fails.
	graceful.Run(func(ctx context.Context) error {
		if err := run(ctx, os.Args[1:], nil); err != nil {
			return fmt.Errorf("dockermanage: %w", err)
		}
		return nil
	})
}

func run(ctx context.Context, args []string, options *cli.RunOptions) error {
	return cli.ParseAndRun(ctx, newRootCommand(), args, options)
}

func newRootCommand() *cli.Command {
	return &cli.Command{
		Name:    "dockermanage",
		Summary: "List and remove containers started by dockermanage",
		SubCommands: []*cli.Command{
			{
				Name:    "ls",
				Usage:   "dockermanage ls",
				Summary: "List containers started by dockermanage",
				Exec: func(ctx context.Context, s *cli.State) error {
					if len(s.Args) > 0 {
						return cli.UsageErrorf("ls takes no arguments")
					}
					return withClient(func(dockerClient *client.Client) error {
						return listContainers(ctx, dockerClient, managedFilter, s.Stdout)
					})
				},
			},
			{
				Name:    "rm",
				Usage:   "dockermanage rm --all",
				Summary: "Remove containers started by dockermanage",
				Flags: cli.FlagsFunc(func(f *flag.FlagSet) {
					f.Bool("all", false, "remove every container started by dockermanage, with its volumes")
				}),
				Exec: func(ctx context.Context, s *cli.State) error {
					if len(s.Args) > 0 {
						return cli.UsageErrorf("rm takes no arguments")
					}
					if !s.GetFlag[bool]("all") {
						return cli.UsageErrorf("rm needs --all to remove every container started by dockermanage")
					}
					return withClient(func(dockerClient *client.Client) error {
						return removeContainers(ctx, dockerClient, managedFilter, s.Stdout)
					})
				},
			},
		},
	}
}

func withClient(fn func(*client.Client) error) (retErr error) {
	dockerClient, err := client.New(client.FromEnv)
	if err != nil {
		return fmt.Errorf("create docker client: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, dockerClient.Close())
	}()
	return fn(dockerClient)
}

func findContainers(
	ctx context.Context,
	dockerClient *client.Client,
	filters client.Filters,
) ([]container.Summary, error) {
	listResult, err := dockerClient.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: filters})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	return listResult.Items, nil
}

func listContainers(ctx context.Context, dockerClient *client.Client, filters client.Filters, stdout io.Writer) error {
	containers, err := findContainers(ctx, dockerClient, filters)
	if err != nil {
		return err
	}
	if len(containers) == 0 {
		_, err := fmt.Fprintln(stdout, "no containers")
		return err
	}
	tableWriter := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tableWriter, "CONTAINER ID\tTYPE\tIMAGE\tCREATED\tSTATUS\tSESSION")
	for _, summary := range containers {
		containerType := summary.Labels[dockerops.ManagedLabelKey]
		if containerType == "" {
			containerType = "-"
		}
		fmt.Fprintf(
			tableWriter,
			"%s\t%s\t%s\t%s\t%s\t%s\n",
			shortID(summary.ID),
			containerType,
			summary.Image,
			formatAge(time.Since(time.Unix(summary.Created, 0))),
			summary.Status,
			summary.Labels[dockerops.SessionLabelKey],
		)
	}
	return tableWriter.Flush()
}

func removeContainers(
	ctx context.Context,
	dockerClient *client.Client,
	filters client.Filters,
	stdout io.Writer,
) error {
	containers, err := findContainers(ctx, dockerClient, filters)
	if err != nil {
		return err
	}
	var errs []error
	removed := 0
	for _, summary := range containers {
		// After an interrupt, stop with one error, not one error for each remaining container.
		if cause := context.Cause(ctx); cause != nil {
			errs = append(errs, fmt.Errorf("stopped after removing %d of %d containers: %w", removed, len(containers), cause))
			break
		}
		if err := dockerops.RemoveContainer(ctx, dockerClient, summary.ID); err != nil {
			if cause := context.Cause(ctx); cause != nil {
				errs = append(errs, fmt.Errorf("stopped after removing %d of %d containers: %w", removed, len(containers), cause))
				break
			}
			errs = append(errs, err)
			continue
		}
		removed++
		fmt.Fprintln(stdout, shortID(summary.ID))
	}
	fmt.Fprintf(stdout, "removed %d %s\n", removed, pluralContainers(removed))
	return errors.Join(errs...)
}

func pluralContainers(count int) string {
	if count == 1 {
		return "container"
	}
	return "containers"
}

func shortID(containerID string) string {
	return containerID[:min(len(containerID), 12)]
}

func formatAge(age time.Duration) string {
	switch {
	case age < time.Minute:
		return "just now"
	case age < time.Hour:
		return fmt.Sprintf("%dm ago", int(age.Minutes()))
	case age < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(age.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(age.Hours()/24))
	}
}
