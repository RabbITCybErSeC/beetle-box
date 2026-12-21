package internal_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const modulePrefix = "github.com/RabbITCybErSeC/beetle-box/"

// allowedInternal is a strict default-deny allowlist of internal/* packages
// each top-level internal package may import (besides itself).
// Any unknown package under internal/ fails immediately until explicitly classified here.
var allowedInternal = map[string][]string{
	"domain":    {},
	"policy":    {"domain"},
	"runtime":   {"domain"},
	"secrets":   {"domain"},
	"workspace": {"domain"},
	"state":     {"domain", "policy"},
	"config":    {"domain", "policy"},
	"proxy":     {"domain", "policy", "secrets", "state"},
	"app":       {"domain", "runtime", "policy", "proxy", "secrets", "workspace", "config", "state"},
	"cli":       {"domain", "app"},
	"tui":       {"domain", "app"},
}

// policyForbiddenStdlib blocks network dialing and OS/process I/O in internal/policy,
// while explicitly permitting pure stdlib helpers like net/netip and net/url.
var policyForbiddenStdlib = []string{
	"net",
	"net/http",
	"os",
	"os/exec",
	"syscall",
}

func TestArchitectureDependencies(t *testing.T) {
	root := findModuleRoot(t)
	fset := token.NewFileSet()

	for _, dir := range []string{"cmd", "internal"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); os.IsNotExist(err) {
			continue
		}

		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}

			relFile, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			relFile = filepath.ToSlash(relFile)
			pkgRelDir := filepath.ToSlash(filepath.Dir(relFile))

			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", relFile, err)
			}

			for _, imp := range f.Imports {
				impPath := strings.Trim(imp.Path.Value, `"`)
				if violation := checkImportRule(relFile, pkgRelDir, impPath); violation != "" {
					t.Error(violation)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
}

func checkImportRule(relFile, pkgRelDir, impPath string) string {
	// Root internal/arch_test.go is the guardrail itself.
	if pkgRelDir == "internal" {
		return ""
	}

	isTestFile := strings.HasSuffix(relFile, "_test.go")
	internalSubpkg, isInternal := strings.CutPrefix(impPath, modulePrefix+"internal/")

	// Production files may never import *test helper packages (e.g. runtimetest, secretstest).
	if !isTestFile && isInternal && !isTestHelperPkg(pkgRelDir) && isTestHelperSubpkg(internalSubpkg) {
		return fmt.Sprintf("%s (production) must not import test-helper package %q", relFile, impPath)
	}

	// cmd/beetle-guest must stay 100% Go stdlib-only: no internal/* and no third-party modules.
	if pkgRelDir == "cmd/beetle-guest" || strings.HasPrefix(pkgRelDir, "cmd/beetle-guest/") {
		if isInternal {
			return fmt.Sprintf("%s (beetle-guest) must not import host internal package %q", relFile, impPath)
		}
		if isThirdPartyImport(impPath) {
			return fmt.Sprintf("%s (beetle-guest) must stay stdlib-only; forbidden third-party import %q", relFile, impPath)
		}
		return ""
	}

	// cmd/beetle is the composition root and may wire everything (except *test packages, checked above).
	if pkgRelDir == "cmd/beetle" || strings.HasPrefix(pkgRelDir, "cmd/beetle/") {
		return ""
	}

	if !strings.HasPrefix(pkgRelDir, "internal/") {
		return ""
	}

	topPkg := topInternalSegment(pkgRelDir)
	allowed, known := allowedInternal[topPkg]
	if !known {
		return fmt.Sprintf("%s: unknown internal package %q not listed in arch_test allowlist", relFile, topPkg)
	}

	// Pure policy engine cannot dial networks or spawn processes,
	// while permitting pure value/parser stdlib packages (net/netip, net/url).
	if topPkg == "policy" && impPath != "net/netip" && impPath != "net/url" {
		for _, bad := range policyForbiddenStdlib {
			if impPath == bad || strings.HasPrefix(impPath, bad+"/") {
				return fmt.Sprintf("%s (internal/policy) must not import %q", relFile, impPath)
			}
		}
	}

	if !isInternal {
		return ""
	}

	targetTop := strings.Split(internalSubpkg, "/")[0]

	// Self-imports (e.g. internal/runtime/runtimetest -> internal/runtime) are permitted.
	if targetTop == topPkg {
		return ""
	}

	// internal/app may only depend on top-level port packages, never concrete subpackages
	// such as internal/runtime/applecli, internal/secrets/keychain, etc. (except *test in _test.go).
	if topPkg == "app" && strings.Contains(internalSubpkg, "/") {
		if !((isTestFile || isTestHelperPkg(pkgRelDir)) && isTestHelperSubpkg(internalSubpkg)) {
			return fmt.Sprintf("%s (internal/app) must depend on port interfaces, not concrete subpackage %q", relFile, impPath)
		}
	}

	if !slices.Contains(allowed, targetTop) {
		return fmt.Sprintf("%s (internal/%s) is not allowed to import %q (allowed internal: %v)", relFile, topPkg, impPath, allowed)
	}

	return ""
}

// TestCheckImportRuleNegative verifies that the architecture guardrail actually rejects
// known-bad imports and permits legitimate Wave 2-6 imports.
func TestCheckImportRuleNegative(t *testing.T) {
	badCases := []struct {
		name      string
		relFile   string
		pkgRelDir string
		impPath   string
	}{
		{
			name:      "domain importing policy",
			relFile:   "internal/domain/x.go",
			pkgRelDir: "internal/domain",
			impPath:   modulePrefix + "internal/policy",
		},
		{
			name:      "policy importing net",
			relFile:   "internal/policy/eval.go",
			pkgRelDir: "internal/policy",
			impPath:   "net",
		},
		{
			name:      "policy importing os/exec",
			relFile:   "internal/policy/eval.go",
			pkgRelDir: "internal/policy",
			impPath:   "os/exec",
		},
		{
			name:      "tui bypassing app to import config",
			relFile:   "internal/tui/view.go",
			pkgRelDir: "internal/tui",
			impPath:   modulePrefix + "internal/config",
		},
		{
			name:      "cli bypassing app to import policy",
			relFile:   "internal/cli/root.go",
			pkgRelDir: "internal/cli",
			impPath:   modulePrefix + "internal/policy",
		},
		{
			name:      "app importing concrete runtime adapter",
			relFile:   "internal/app/sandbox.go",
			pkgRelDir: "internal/app",
			impPath:   modulePrefix + "internal/runtime/applecli",
		},
		{
			name:      "app importing concrete secrets adapter",
			relFile:   "internal/app/doctor.go",
			pkgRelDir: "internal/app",
			impPath:   modulePrefix + "internal/secrets/keychain",
		},
		{
			name:      "production app importing runtimetest fake",
			relFile:   "internal/app/sandbox.go",
			pkgRelDir: "internal/app",
			impPath:   modulePrefix + "internal/runtime/runtimetest",
		},
		{
			name:      "production cmd/beetle importing secretstest fake",
			relFile:   "cmd/beetle/main.go",
			pkgRelDir: "cmd/beetle",
			impPath:   modulePrefix + "internal/secrets/secretstest",
		},
		{
			name:      "beetle-guest importing third-party module",
			relFile:   "cmd/beetle-guest/main.go",
			pkgRelDir: "cmd/beetle-guest",
			impPath:   "github.com/spf13/cobra",
		},
		{
			name:      "beetle-guest importing host internal package",
			relFile:   "cmd/beetle-guest/main.go",
			pkgRelDir: "cmd/beetle-guest",
			impPath:   modulePrefix + "internal/domain",
		},
		{
			name:      "unknown internal package fails closed",
			relFile:   "internal/mystery/x.go",
			pkgRelDir: "internal/mystery",
			impPath:   "fmt",
		},
	}

	for _, tc := range badCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if got := checkImportRule(tc.relFile, tc.pkgRelDir, tc.impPath); got == "" {
				t.Fatalf("expected violation for %s importing %q, got none", tc.relFile, tc.impPath)
			}
		})
	}

	goodCases := []struct {
		name      string
		relFile   string
		pkgRelDir string
		impPath   string
	}{
		{
			name:      "policy importing net/netip",
			relFile:   "internal/policy/engine.go",
			pkgRelDir: "internal/policy",
			impPath:   "net/netip",
		},
		{
			name:      "policy importing net/url",
			relFile:   "internal/policy/engine.go",
			pkgRelDir: "internal/policy",
			impPath:   "net/url",
		},
		{
			name:      "proxy importing secrets",
			relFile:   "internal/proxy/gateway.go",
			pkgRelDir: "internal/proxy",
			impPath:   modulePrefix + "internal/secrets",
		},
		{
			name:      "proxy importing state",
			relFile:   "internal/proxy/proxy.go",
			pkgRelDir: "internal/proxy",
			impPath:   modulePrefix + "internal/state",
		},
		{
			name:      "app test importing runtimetest",
			relFile:   "internal/app/app_test.go",
			pkgRelDir: "internal/app",
			impPath:   modulePrefix + "internal/runtime/runtimetest",
		},
	}

	for _, tc := range goodCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if got := checkImportRule(tc.relFile, tc.pkgRelDir, tc.impPath); got != "" {
				t.Fatalf("unexpected violation for %s importing %q: %s", tc.relFile, tc.impPath, got)
			}
		})
	}
}

func isThirdPartyImport(impPath string) bool {
	first := impPath
	if idx := strings.IndexByte(impPath, '/'); idx >= 0 {
		first = impPath[:idx]
	}
	return strings.Contains(first, ".")
}

func isTestHelperSubpkg(subpkg string) bool {
	parts := strings.Split(subpkg, "/")
	last := parts[len(parts)-1]
	return strings.HasSuffix(last, "test")
}

func isTestHelperPkg(pkgRelDir string) bool {
	return strings.HasSuffix(filepath.Base(pkgRelDir), "test")
}

func topInternalSegment(pkgRelDir string) string {
	rest := strings.TrimPrefix(pkgRelDir, "internal/")
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		return rest[:idx]
	}
	return rest
}

func findModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}
