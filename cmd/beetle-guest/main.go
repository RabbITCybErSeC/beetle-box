// Command beetle-guest is the static Linux guest helper executed inside sandboxes.
// It intentionally depends only on the Go standard library.
package main

import (
	"fmt"
	"os"
)

var (
	version   = "dev"
	buildTime = "unknown"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 0
	}

	switch args[0] {
	case "--version", "-v":
		if buildTime != "" && buildTime != "unknown" {
			fmt.Printf("beetle-guest %s (built %s)\n", version, buildTime)
		} else {
			fmt.Printf("beetle-guest %s\n", version)
		}
		return 0
	case "--help", "-h", "help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "beetle-guest: unknown argument %q\n", args[0])
		printUsage()
		return 2
	}
}

func printUsage() {
	fmt.Println("usage: beetle-guest [--version | --help]")
}
