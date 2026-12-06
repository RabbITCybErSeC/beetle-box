package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/RabbITCybErSeC/beetle-box/internal/app"
	"github.com/RabbITCybErSeC/beetle-box/internal/app/apptest"
	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
)

func TestProfileCLIAndApprovedResume(t *testing.T) {
	harness := apptest.NewHarness(t)
	runOK := func(args ...string) string {
		t.Helper()
		code, output, failure := runCLI(t, harness, args...)
		if code != domain.ExitOK {
			t.Fatalf("%v: exit %d: %s", args, code, failure)
		}
		return output
	}
	runOK("profile", "copy", "agent-only", "custom")
	if output := runOK("profile", "ls"); !strings.Contains(output, "builtin") || !strings.Contains(output, "custom") || !strings.Contains(output, "user") {
		t.Fatalf("profile list missing source metadata: %s", output)
	}
	runOK("profile", "validate", "custom")
	readProfile := func() app.ProfileDetails {
		t.Helper()
		var profile app.ProfileDetails
		if err := json.Unmarshal([]byte(runOK("profile", "show", "custom", "--json")), &profile); err != nil {
			t.Fatal(err)
		}
		return profile
	}
	before := readProfile()
	repo, _ := apptest.InitGitRepo(t, map[string]string{"README.md": "example"})
	var created app.CreateSandboxResult
	if err := json.Unmarshal([]byte(runOK("create", repo, "--profile", "custom", "--json")), &created); err != nil {
		t.Fatal(err)
	}
	runOK("stop", created.Sandbox.ID)

	code, _, failure := runCLI(t, harness, "profile", "rule", "add", "custom", "allow", "exa mple.org", "--port", "70000")
	if code != domain.ExitUsage || !strings.Contains(failure, "rules[") || !strings.Contains(failure, ".host") ||
		!strings.Contains(failure, ".port") || readProfile().Revision != before.Revision {
		t.Fatalf("invalid edit did not report both problems without writing: %d %s", code, failure)
	}
	runOK("profile", "rule", "add", "custom", "allow", "extra.example.org", "--port", "443")
	after := readProfile()
	code, _, failure = runCLI(t, harness, "resume", created.Sandbox.ID, "--no-input")
	if code != domain.ExitApprovalRequired || !strings.Contains(failure, "APPROVAL_REQUIRED") ||
		!strings.Contains(failure, "[WIDENS]") || !strings.Contains(failure, "extra.example.org") {
		t.Fatalf("unapproved resume did not display the widening diff (exit %d): %s", code, failure)
	}
	code, _, failure = runCLI(t, harness, "resume", created.Sandbox.ID, "--approve-revision", string(before.Revision), "--json")
	var envelope struct {
		Code  string    `json:"code"`
		Drift app.Drift `json:"drift"`
	}
	if code != domain.ExitApprovalRequired || json.Unmarshal([]byte(failure), &envelope) != nil ||
		envelope.Code != "APPROVAL_REQUIRED" || envelope.Drift.ToHash != after.Revision {
		t.Fatalf("wrong hash must produce a structured diff and exit 3: %d %s", code, failure)
	}
	runOK("resume", created.Sandbox.ID, "--approve-revision", string(after.Revision))
	runOK("profile", "rule", "rm", "custom", "1")
	if profile := readProfile(); len(profile.Rules) != len(after.Rules)-1 {
		t.Fatal("profile rule rm did not remove the indexed rule")
	}
}
