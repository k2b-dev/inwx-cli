package mutation

import (
	"github.com/k2b-dev/inwx-cli/internal/dns"
)

// Skipped is a saved record that a restore leaves alone.
type Skipped struct {
	Record dns.Record `json:"record"`
	Reason string     `json:"reason"`
}

type RestorePlan struct {
	Create  []dns.Record
	Skipped []Skipped
	Expect  string
}

// Restore plans the creation of saved records that are missing in a zone.
// It never plans a change or deletion. The token covers the whole zone except
// SOA, whose serial number changes with every write.
func Restore(target Target, zone string, current, missing []dns.Record) RestorePlan {
	plan := RestorePlan{Create: []dns.Record{}, Skipped: []Skipped{}}
	before := make([]dns.Record, 0, len(current))
	for _, record := range current {
		if record.Type != "SOA" {
			before = append(before, record)
		}
	}
	state := append([]dns.Record{}, current...)

	for _, saved := range missing {
		requested, err := dns.Recreate(saved)
		if err == nil {
			err = ownerConflict(ownerRecords(state, requested.Name, ""), requested)
		}
		if err != nil {
			plan.Skipped = append(plan.Skipped, Skipped{Record: saved, Reason: err.Error()})
			continue
		}
		plan.Create = append(plan.Create, requested)
		state = append(state, requested)
	}
	plan.Expect = tokenOver(target, zone, "restore", before, plan.Create)
	return plan
}
