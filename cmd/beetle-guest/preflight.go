package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
)

var defaultCABundlePaths = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/cert.pem",
}

func runPreflight(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	fs.SetOutput(stderr)

	agent := fs.String("agent", "", "coding agent binary name or path")
	caBundle := fs.String("ca-bundle", "", "CA certificate bundle file path")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *agent == "" {
		fmt.Fprintln(stderr, "preflight: --agent is required")
		return 2
	}

	agentPath, err := checkExecutableAgent(*agent)
	if err != nil {
		fmt.Fprintf(stderr, "preflight: agent check failed: %v\n", err)
		return 1
	}

	caPath, err := checkCABundle(*caBundle)
	if err != nil {
		fmt.Fprintf(stderr, "preflight: ca-bundle check failed: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "preflight: ok (agent=%s, ca_bundle=%s)\n", agentPath, caPath)
	return 0
}

func checkExecutableAgent(name string) (string, error) {
	resolved, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%q not found on PATH: %w", name, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", resolved, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", resolved)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s is not executable", resolved)
	}
	return resolved, nil
}

func checkCABundle(explicitPath string) (string, error) {
	if explicitPath != "" {
		if err := validateNonEmptyRegularFile(explicitPath); err != nil {
			return "", err
		}
		return explicitPath, nil
	}

	for _, candidate := range defaultCABundlePaths {
		if err := validateNonEmptyRegularFile(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no non-empty CA bundle found in %v", defaultCABundlePaths)
}

func validateNonEmptyRegularFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() == 0 {
		return fmt.Errorf("%s is empty", path)
	}
	return nil
}
