// Package snapshot reads the output of "inwx dns export" and compares it with
// the current state of a zone.
package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	"github.com/k2b-dev/inwx-cli/internal/dns"
)

const (
	SchemaVersion = "inwx.cli/v1"
	Command       = "dns.export"

	maxSize = 64 << 20
)

type Zone struct {
	Name    string       `json:"name"`
	Type    string       `json:"type"`
	Records []dns.Record `json:"records"`
}

type Data struct {
	ExportedAt time.Time `json:"exported_at"`
	Zones      []Zone    `json:"zones"`
}

type Snapshot struct {
	Environment string
	Data
}

// Read accepts only a complete, consistent export. A damaged file must not
// look like a zone with fewer records.
func Read(reader io.Reader) (Snapshot, error) {
	content, err := io.ReadAll(io.LimitReader(reader, maxSize+1))
	if err != nil {
		return Snapshot{}, err
	}
	if len(content) > maxSize {
		return Snapshot{}, errors.New("file exceeds 64 MiB")
	}
	// The JSON decoder would silently replace the invalid bytes.
	if !utf8.Valid(content) {
		return Snapshot{}, errors.New("file is not valid UTF-8 text")
	}
	var envelope struct {
		SchemaVersion string `json:"schema_version"`
		Command       string `json:"command"`
		Environment   string `json:"environment"`
		OK            bool   `json:"ok"`
		Data          Data   `json:"data"`
	}
	if err := json.Unmarshal(content, &envelope); err != nil {
		return Snapshot{}, fmt.Errorf("not a complete JSON document: %w", err)
	}
	if envelope.SchemaVersion != SchemaVersion || envelope.Command != Command || !envelope.OK {
		return Snapshot{}, errors.New(`not the output of "inwx dns export"`)
	}
	if envelope.Environment == "" || envelope.Data.ExportedAt.IsZero() || envelope.Data.Zones == nil {
		return Snapshot{}, errors.New("environment, exported_at, or zones is missing")
	}

	seen := make(map[string]bool)
	for index := range envelope.Data.Zones {
		zone := &envelope.Data.Zones[index]
		if seen[zone.Name] {
			return Snapshot{}, fmt.Errorf("zone %q appears twice", zone.Name)
		}
		seen[zone.Name] = true
		if err := zone.validate(); err != nil {
			return Snapshot{}, fmt.Errorf("zone %q: %w", zone.Name, err)
		}
	}
	return Snapshot{Environment: envelope.Environment, Data: envelope.Data}, nil
}

func (snapshot Snapshot) Zone(name string) (Zone, bool) {
	for _, zone := range snapshot.Zones {
		if zone.Name == name {
			return zone, true
		}
	}
	return Zone{}, false
}

func (zone Zone) validate() error {
	if name, err := dns.ZoneFromAPI(zone.Name); err != nil || name != zone.Name {
		return errors.New("zone name is not in canonical form")
	}
	if zone.Records == nil {
		return errors.New("records are missing")
	}
	seen := make(map[string]bool)
	for _, record := range zone.Records {
		if seen[record.ID] {
			return fmt.Errorf("record ID %q appears twice", record.ID)
		}
		seen[record.ID] = true
		if err := validateRecord(zone.Name, record); err != nil {
			return fmt.Errorf("record %q (%s %s): %w", record.ID, record.Name, record.Type, err)
		}
	}
	return nil
}

// validateRecord requires the exact form an export writes, so that an edited
// file fails here instead of showing up as a difference.
func validateRecord(zone string, record dns.Record) error {
	raw := dns.RawRecord{
		ID:      dns.StringID(record.ID),
		Name:    record.FQDN,
		Type:    record.Type,
		Content: record.Value,
		TTL:     record.TTL,
	}
	if record.Priority != nil {
		raw.Priority = uint64(*record.Priority)
	}
	if redirect := record.Redirect; redirect != nil {
		raw.RedirectType = redirect.Type
		raw.RedirectAppend = redirect.Append
		raw.RedirectTitle = redirect.Title
		raw.RedirectDescription = redirect.Description
		raw.RedirectKeywords = redirect.Keywords
		raw.RedirectFavIcon = redirect.FavIcon
	}
	canonical, err := dns.FromAPI(zone, raw)
	if err != nil {
		return err
	}
	if record.Zone != canonical.Zone || record.Name != canonical.Name ||
		record.FQDN != canonical.FQDN || record.Type != canonical.Type ||
		record.Value != canonical.Value || !sameSettings(record, canonical) {
		return errors.New("record is not in canonical form")
	}
	return nil
}

type Changed struct {
	Saved   dns.Record `json:"saved"`
	Current dns.Record `json:"current"`
}

// Difference separates what a saved zone and the current zone do not share.
// Changed holds records with the same name, type, and value but another TTL,
// priority, or redirect setting.
type Difference struct {
	Missing []dns.Record `json:"missing"`
	Extra   []dns.Record `json:"extra"`
	Changed []Changed    `json:"changed"`
}

func (difference Difference) Empty() bool {
	return len(difference.Missing) == 0 && len(difference.Extra) == 0 && len(difference.Changed) == 0
}

// Compare ignores record IDs and SOA records. Both change when a zone moves
// to another account, and SOA also changes with every write.
func Compare(saved, current []dns.Record) Difference {
	type identity struct{ name, recordType, value string }
	key := func(record dns.Record) identity {
		return identity{record.Name, record.Type, record.Value}
	}

	difference := Difference{Missing: []dns.Record{}, Extra: []dns.Record{}, Changed: []Changed{}}
	remaining := make(map[identity][]dns.Record)
	for _, record := range current {
		if record.Type != "SOA" {
			remaining[key(record)] = append(remaining[key(record)], record)
		}
	}
	take := func(id identity, matches func(dns.Record) bool) (dns.Record, bool) {
		for index, candidate := range remaining[id] {
			if matches(candidate) {
				rest := append([]dns.Record{}, remaining[id][:index]...)
				remaining[id] = append(rest, remaining[id][index+1:]...)
				return candidate, true
			}
		}
		return dns.Record{}, false
	}

	unmatched := make([]dns.Record, 0)
	for _, record := range saved {
		if record.Type == "SOA" {
			continue
		}
		if _, ok := take(key(record), func(candidate dns.Record) bool {
			return sameSettings(record, candidate)
		}); !ok {
			unmatched = append(unmatched, record)
		}
	}
	for _, record := range unmatched {
		candidate, ok := take(key(record), func(dns.Record) bool { return true })
		if ok {
			difference.Changed = append(difference.Changed, Changed{Saved: record, Current: candidate})
			continue
		}
		difference.Missing = append(difference.Missing, record)
	}
	for _, records := range remaining {
		difference.Extra = append(difference.Extra, records...)
	}
	dns.SortRecords(difference.Missing)
	dns.SortRecords(difference.Extra)
	return difference
}

func sameSettings(left, right dns.Record) bool {
	if left.TTL != right.TTL {
		return false
	}
	if (left.Priority == nil) != (right.Priority == nil) ||
		left.Priority != nil && *left.Priority != *right.Priority {
		return false
	}
	return (left.Redirect == nil) == (right.Redirect == nil) &&
		(left.Redirect == nil || *left.Redirect == *right.Redirect)
}
