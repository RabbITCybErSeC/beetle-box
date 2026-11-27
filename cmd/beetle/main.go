// Command beetle is the host CLI and TUI entrypoint for Beetle Box.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

var (
	version   = "dev"
	buildTime = "unknown"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stdout, "beetle %s (status: ready)\n", version)
		return domain.ExitOK
	}
	switch args[0] {
	case "--version", "-v":
		if buildTime != "" && buildTime != "unknown" {
			fmt.Fprintf(stdout, "beetle %s (built %s)\n", version, buildTime)
		} else {
			fmt.Fprintf(stdout, "beetle %s\n", version)
		}
		return domain.ExitOK
	case "--help", "-h", "help":
		fmt.Fprintf(stdout, "Usage: beetle [--version | --help]\n")
		return domain.ExitOK
	default:
		fmt.Fprintf(stderr, "beetle: unknown command or flag %q (run 'beetle --help')\n", args[0])
		return domain.ExitUsage
	}
}
