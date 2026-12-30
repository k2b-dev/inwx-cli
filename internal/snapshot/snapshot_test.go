package snapshot

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/k2b-dev/inwx-cli/internal/dns"
)

const recordA = `{"id":"1","zone":"example.test.","name":"www","fqdn":"www.example.test.","type":"A","value":"192.0.2.1","ttl":300}`

func document(zones string) string {
	return fmt.Sprintf(`{"schema_version":"inwx.cli/v1","command":"dns.export","environment":"ote",`+
		`"ok":true,"data":{"exported_at":"2026-01-02T03:04:05Z","zones":%s}}`, zones)
}

func zoneWith(records string) string {
	return document(`[{"name":"example.test.","type":"MASTER","records":` + records + `}]`)
}

func TestReadAcceptsAnExport(t *testing.T) {
	t.Parallel()
	snapshot, err := Read(strings.NewReader(zoneWith("[" + recordA + "]")))
	if err != nil {
		t.Fatal(err)
	}
	zone, ok := snapshot.Zone("example.test.")
	if !ok || len(zone.Records) != 1 || snapshot.Environment != "ote" {
		t.Fatalf("unexpected snapshot %#v", snapshot)
	}
}

func TestReadRefusesDamagedFiles(t *testing.T) {
	t.Parallel()
	complete := zoneWith("[" + recordA + "]")
	for name, content := range map[string]string{
		"empty":            "",
		"cut off":          complete[:len(complete)-10],
		"two documents":    complete + complete,
		"other command":    strings.Replace(complete, "dns.export", "dns.records.list", 1),
		"other schema":     strings.Replace(complete, "cli/v1", "cli/v2", 1),
		"error envelope":   strings.Replace(complete, `"ok":true`, `"ok":false`, 1),
		"no environment":   strings.Replace(complete, `"ote"`, `""`, 1),
		"no time":          strings.Replace(complete, `"exported_at":"2026-01-02T03:04:05Z",`, "", 1),
		"no zones":         document("null"),
		"no records":       zoneWith("null"),
		"zone twice":       document(`[{"name":"example.test.","records":[]},{"name":"example.test.","records":[]}]`),
		"zone form":        document(`[{"name":"Example.test","records":[]}]`),
		"record twice":     zoneWith("[" + recordA + "," + recordA + "]"),
		"record elsewhere": zoneWith("[" + strings.ReplaceAll(recordA, "www.example.test.", "www.example.com.") + "]"),
		"edited name":      zoneWith("[" + strings.Replace(recordA, `"www"`, `"mail"`, 1) + "]"),
		"invalid UTF-8":    strings.Replace(complete, "MASTER", "MASTER\xe9", 1),
		"MX priority":      zoneWith("[" + strings.Replace(recordA, `"A","value":"192.0.2.1"`, `"MX","value":"mail.example.com."`, 1) + "]"),
		"URL settings":     zoneWith("[" + strings.Replace(recordA, `"A"`, `"URL"`, 1) + "]"),
		"no ID":            zoneWith("[" + strings.Replace(recordA, `"id":"1"`, `"id":""`, 1) + "]"),
	} {
		if snapshot, err := Read(strings.NewReader(content)); err == nil {
			t.Errorf("%s: accepted %#v", name, snapshot)
		}
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	ten, twenty := uint16(10), uint16(20)
	record := func(id, name, recordType, value string, ttl int, priority *uint16) dns.Record {
		return dns.Record{ID: id, Name: name, Type: recordType, Value: value, TTL: ttl, Priority: priority}
	}
	saved := []dns.Record{
		record("1", "@", "SOA", "serial 1", 300, nil),
		record("2", "same", "A", "192.0.2.1", 300, nil),
		record("3", "ttl", "A", "192.0.2.1", 300, nil),
		record("4", "@", "MX", "mail.example.com.", 300, &ten),
		record("5", "gone", "TXT", "text", 300, nil),
		record("6", "twice", "A", "192.0.2.1", 300, nil),
		record("7", "twice", "A", "192.0.2.1", 600, nil),
		{ID: "8", Name: "go", Type: "URL", Value: "https://example.com/", Redirect: &dns.Redirect{Type: "FRAME"}},
	}
	current := []dns.Record{
		record("91", "@", "SOA", "serial 2", 300, nil),
		record("92", "same", "A", "192.0.2.1", 300, nil),
		record("93", "ttl", "A", "192.0.2.1", 600, nil),
		record("94", "@", "MX", "mail.example.com.", 300, &twenty),
		record("95", "new", "TXT", "text", 300, nil),
		record("96", "twice", "A", "192.0.2.1", 600, nil),
		record("97", "twice", "A", "192.0.2.1", 300, nil),
		{ID: "98", Name: "go", Type: "URL", Value: "https://example.com/", Redirect: &dns.Redirect{Type: "HEADER302"}},
	}
	difference := Compare(saved, current)
	if len(difference.Missing) != 1 || difference.Missing[0].ID != "5" {
		t.Errorf("missing: %#v", difference.Missing)
	}
	if len(difference.Extra) != 1 || difference.Extra[0].ID != "95" {
		t.Errorf("extra: %#v", difference.Extra)
	}
	ids := make([]string, 0)
	for _, change := range difference.Changed {
		ids = append(ids, change.Saved.ID+">"+change.Current.ID)
	}
	if strings.Join(ids, " ") != "3>93 4>94 8>98" {
		t.Errorf("changed: %v", ids)
	}
	if !Compare(saved, saved).Empty() || difference.Empty() {
		t.Error("Empty is wrong")
	}
	content, err := json.Marshal(Compare(nil, nil))
	if err != nil || string(content) != `{"missing":[],"extra":[],"changed":[]}` {
		t.Errorf("empty lists must be arrays: %s", content)
	}
}
