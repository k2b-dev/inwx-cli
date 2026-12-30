package mutation

import (
	"strings"
	"testing"

	"github.com/k2b-dev/inwx-cli/internal/dns"
)

func TestRestorePlansOnlySafeCreates(t *testing.T) {
	t.Parallel()
	current := []dns.Record{
		record("1", "@", "SOA", "serial 1"),
		record("2", "alias", "CNAME", "target.example."),
		record("3", "text", "TXT", "Same"),
	}
	missing := []dns.Record{
		record("11", "new", "A", "192.0.2.1"),
		record("12", "alias", "A", "192.0.2.1"),
		record("13", "text", "TXT", "same"),
		record("14", "@", "NS", "ns.example."),
		record("15", "both", "A", "192.0.2.1"),
		record("16", "both", "CNAME", "target.example."),
	}
	plan := Restore(ote, "example.test.", current, missing)
	if len(plan.Create) != 2 || plan.Create[0].Name != "new" || plan.Create[1].Name != "both" ||
		plan.Create[1].Type != "A" || plan.Create[0].ID != "" {
		t.Fatalf("unexpected creates %#v", plan.Create)
	}
	reasons := make([]string, 0)
	for _, skipped := range plan.Skipped {
		reasons = append(reasons, skipped.Record.ID+" "+skipped.Reason)
	}
	want := []string{"12 CNAME", "13 another record already has this name, type, and value: ID 3", "14 record type NS", "16 CNAME"}
	if len(reasons) != len(want) {
		t.Fatalf("unexpected skips %q", reasons)
	}
	for index := range want {
		if !strings.HasPrefix(reasons[index], want[index]) {
			t.Errorf("skip %d: got %q, want prefix %q", index, reasons[index], want[index])
		}
	}
}

func TestRestoreAppliesTheSameCNAMERuleAsCreate(t *testing.T) {
	t.Parallel()
	current := []dns.Record{record("1", "@", "SOA", "serial 1")}
	plan := Restore(ote, "example.test.", current, []dns.Record{record("11", "@", "CNAME", "target.example.")})
	if len(plan.Create) != 0 || len(plan.Skipped) != 1 {
		t.Fatalf("a CNAME next to the SOA record was planned: %#v", plan)
	}
}

func TestRestoreTokenCoversZoneAccountAndPlan(t *testing.T) {
	t.Parallel()
	current := []dns.Record{record("1", "@", "SOA", "serial 1"), record("2", "keep", "A", "192.0.2.1")}
	missing := []dns.Record{record("11", "new", "A", "192.0.2.1")}
	expect := Restore(ote, "example.test.", current, missing).Expect

	serial := []dns.Record{record("1", "@", "SOA", "serial 2"), current[1]}
	if Restore(ote, "example.test.", serial, missing).Expect != expect {
		t.Error("a new SOA serial must not invalidate a preview")
	}
	changed := append([]dns.Record{}, current...)
	changed[1].TTL++
	for name, other := range map[string]string{
		"zone state":  Restore(ote, "example.test.", changed, missing).Expect,
		"plan":        Restore(ote, "example.test.", current, nil).Expect,
		"account":     Restore(Target{"ote", "other"}, "example.test.", current, missing).Expect,
		"environment": Restore(Target{"production", "operator"}, "example.test.", current, missing).Expect,
	} {
		if other == expect {
			t.Errorf("the token does not cover the %s", name)
		}
	}
}
