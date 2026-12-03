// Command beetle-guest is the static Linux guest helper executed inside sandboxes.
// It intentionally depends only on the Go standard library.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

var (
	version   = "dev"
	buildTime = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	switch args[0] {
	case "forward":
		return runForward(ctx, args[1:], stderr)
	case "supervise":
		return runSupervise(ctx, args[1:], stderr)
	case "attach":
		return runAttach(ctx, args[1:], stdin, stdout, stderr)
	case "preflight":
		return runPreflight(args[1:], stdout, stderr)
	case "--version", "-v":
		if buildTime != "" && buildTime != "unknown" {
			fmt.Fprintf(stdout, "beetle-guest %s (built %s)\n", version, buildTime)
		} else {
			fmt.Fprintf(stdout, "beetle-guest %s\n", version)
		}
		return 0
	case "--help", "-h", "help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "beetle-guest: unknown command %q\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: beetle-guest <forward | supervise | attach | preflight | --version | --help>")
}
