// Package dockermanage starts, waits for, and cleans up Docker containers from Go. It is a thin,
// opinionated layer over the official Docker client (github.com/moby/moby/client).
//
// It does not depend on the testing package, so you can use it in tools, local development
// setups, and services, as well as in tests.
//
// Create a [Manager] with [New], then call [Manager.Start] with an image and functional
// [StartOption] values such as [WithPort] and [WithEnv]. Start returns a [Container] handle. Use
// [Container.WaitReady] with a custom [ReadinessFunc] to block until the service inside the
// container accepts connections, and [Container.Addr] to get an address to connect to.
//
// Every container gets the [ManagedLabelKey] label and a label that identifies the Manager that
// started it. [Manager.ListAll], [Manager.StopAll], and [Manager.RemoveAll] only affect containers
// that the same Manager started, so two programs that use this package do not remove each other's
// containers.
//
// Database-specific sub-packages (for example, postgres) provide defaults for common databases.
package dockermanage
