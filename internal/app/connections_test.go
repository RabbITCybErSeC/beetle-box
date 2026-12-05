package app

import (
	"testing"
	"time"

	"github.com/RabbITCybErSeC/beetle-box/internal/state"
)

func TestConnectionsGroupsByHostPortDecisionBeforeLimiting(t *testing.T) {
	ctx := t.Context()
	harness := newTestHarness(t)
	const id = "bbtest-connections"
	if err := harness.state.WithLock(ctx, id, func(_ *state.SandboxRecord) error { return nil }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for index, event := range []struct {
		port   int
		kind   string
		source string
		reason string
		rule   string
	}{
		{443, "egress_denied", "proxy", "explicit_block", "deny-test"},
		{80, "egress_denied", "proxy", "no_matching_allow", ""},
		{443, "egress_allowed", "proxy", "allowed", "allow-test"},
		{443, "egress_denied", "proxy", "ssrf_blocked", ""},
		{443, "egress_denied", "app", "not-a-proxy-event", ""},
	} {
		if err := harness.events.Append(ctx, ActivityEvent{
			ID: newID("ev"), SandboxID: id, Source: event.source, Kind: event.kind, Timestamp: now.Add(time.Duration(index) * time.Second),
			Fields: map[string]any{"host": "group.test", "port": event.port, "reason": event.reason, "matched_rule": event.rule},
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := harness.svcs.Policy.Connections(ctx, id, 2)
	if err != nil || len(rows) != 2 {
		t.Fatalf("want two grouped rows, got %+v, %v", rows, err)
	}
	if row := rows[0]; row.Decision != "blocked" || row.Port != 443 || row.Count != 2 ||
		row.Reason != "ssrf_blocked" || row.MatchedRule != "" || !row.LastSeen.Equal(now.Add(3*time.Second)) {
		t.Fatalf("wrong latest blocked row: %+v", row)
	}
	if row := rows[1]; row.Decision != "allowed" || row.Count != 1 || row.MatchedRule != "allow-test" {
		t.Fatalf("wrong allowed row: %+v", row)
	}
}
