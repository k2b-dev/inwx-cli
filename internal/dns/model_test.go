package dns

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeZoneAndNames(t *testing.T) {
	t.Parallel()

	zone, err := NormalizeZone("Bücher.Example.")
	if err != nil {
		t.Fatal(err)
	}
	if zone != "xn--bcher-kva.example." {
		t.Fatalf("unexpected zone %q", zone)
	}

	name, fqdn, err := NormalizeInputName("@", zone)
	if err != nil {
		t.Fatal(err)
	}
	if name != "@" || fqdn != zone {
		t.Fatalf("unexpected apex %q %q", name, fqdn)
	}

	name, fqdn, err = NormalizeInputName("WWW", zone)
	if err != nil {
		t.Fatal(err)
	}
	if name != "www" || fqdn != "www."+zone {
		t.Fatalf("unexpected relative name %q %q", name, fqdn)
	}
}

func TestNormalizeNameRejectsOutsideZone(t *testing.T) {
	t.Parallel()

	_, _, err := NormalizeInputName("outside.example.net.", "example.com.")
	if err == nil {
		t.Fatal("expected outside-zone error")
	}
}

func TestNameserverInfoFixture(t *testing.T) {
	t.Parallel()

	path := filepath.Join("..", "inwx", "testdata", "nameserver-info-records.json")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Data struct {
			Records []RawRecord `json:"record"`
		} `json:"resData"`
	}
	if err := json.Unmarshal(content, &envelope); err != nil {
		t.Fatal(err)
	}

	records := make([]Record, 0, len(envelope.Data.Records))
	for _, raw := range envelope.Data.Records {
		record, err := FromAPI("example.test.", raw)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if len(records) != 5 {
		t.Fatalf("got %d records, want 5", len(records))
	}
	if records[4].Type != "MX" || records[4].Priority == nil || *records[4].Priority != 10 {
		t.Fatalf("unexpected MX record %#v", records[4])
	}
}

func TestServiceTargetGetsTrailingDot(t *testing.T) {
	t.Parallel()

	record, err := FromAPI("example.test.", RawRecord{
		ID:       "91",
		Name:     "_sip._tcp.example.test",
		Type:     "SRV",
		Content:  "5 5060 sip.example.test",
		TTL:      300,
		Priority: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Value != "5 5060 sip.example.test." {
		t.Fatalf("unexpected service value %q", record.Value)
	}
	if record.Priority == nil || *record.Priority != 10 {
		t.Fatalf("service priority missing: %#v", record)
	}
}

func TestFromAPIPreservesNonCanonicalTargetReadOnly(t *testing.T) {
	t.Parallel()

	record, err := FromAPI("example.com.", RawRecord{
		ID:      "92",
		Name:    "gw.it.example.com",
		Type:    "CNAME",
		Content: "192_0_2_43.rz.it.example.com",
		TTL:     300,
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.ID != "92" || record.Value != "192_0_2_43.rz.it.example.com." {
		t.Fatalf("provider target was not preserved: %#v", record)
	}
}

func TestStringIDAcceptsStringAndInteger(t *testing.T) {
	t.Parallel()

	for _, input := range []string{`"123"`, `123`} {
		var id StringID
		if err := json.Unmarshal([]byte(input), &id); err != nil {
			t.Fatal(err)
		}
		if id != "123" {
			t.Fatalf("got %q from %s", id, input)
		}
	}
}

func TestNewRecordNormalizesMutableTypes(t *testing.T) {
	t.Parallel()
	priority := uint16(10)
	cases := []struct {
		recordType string
		value      string
		priority   *uint16
		want       string
	}{
		{"A", "192.0.2.1", nil, "192.0.2.1"},
		{"AAAA", "2001:0db8::1", nil, "2001:db8::1"},
		{"CNAME", "Target.Example", nil, "target.example."},
		{"CNAME", "192_0_2_43.RZ.it.example.com", nil, "192_0_2_43.rz.it.example.com."},
		{"CNAME", "_Service.Bücher.Example.", nil, "_service.xn--bcher-kva.example."},
		{"TXT", "exact text", nil, "exact text"},
		{"MX", "Mail.Example.", &priority, "mail.example."},
	}
	for _, test := range cases {
		test := test
		t.Run(test.recordType, func(t *testing.T) {
			record, err := NewRecord(
				"example.test", "WWW", test.recordType, test.value, 300, test.priority,
			)
			if err != nil {
				t.Fatal(err)
			}
			if record.Name != "www" || record.Value != test.want {
				t.Fatalf("unexpected record %#v", record)
			}
		})
	}
}

func TestNewRecordRejectsMalformedAndUnsupportedInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		recordType string
		value      string
		ttl        int
		priority   *uint16
	}{
		{"A", "2001:db8::1", 300, nil},
		{"AAAA", "192.0.2.1", 300, nil},
		{"CNAME", "bad_!.example.test", 300, nil},
		{"TXT", "line\nbreak", 300, nil},
		{"SRV", "value", 300, nil},
		{"A", "192.0.2.1", 299, nil},
		{"MX", "mail.example", 300, nil},
	}
	for _, test := range cases {
		if _, err := NewRecord(
			"example.test", "www", test.recordType, test.value, test.ttl, test.priority,
		); err == nil {
			t.Fatalf("accepted invalid %s value %q", test.recordType, test.value)
		}
	}
}

func TestCNAMETargetRejectsMalformedNames(t *testing.T) {
	for _, target := range []string{"", " target.example", "a_.example..", "a_..example", "-a_.example", "a_-.example", "*.example", "é_.example", "a_/b.example", strings.Repeat("a", 64) + "_.example", strings.Repeat("a_"+strings.Repeat("a", 60)+".", 4) + "example"} {
		t.Run(target, func(t *testing.T) {
			if _, err := NewRecord("example.test", "www", "CNAME", target, 300, nil); err == nil {
				t.Fatalf("accepted malformed target %q", target)
			}
		})
	}
	priority := uint16(10)
	if _, err := NewRecord("example.test", "@", "MX", "mail_host.example", 300, &priority); err == nil {
		t.Fatal("MX hostname validation unexpectedly changed")
	}
}

func TestFromAPIKeepsUnusualRecords(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		raw       RawRecord
		wantName  string
		wantValue string
	}{
		{RawRecord{Name: "*.example.test", Type: "A", Content: "192.0.2.1"}, "*", "192.0.2.1"},
		{RawRecord{Name: "FOO.*.example.test", Type: "TXT", Content: "A b"}, "foo.*", "A b"},
		{RawRecord{Name: "Bücher.example.test", Type: "A", Content: "bad"}, "xn--bcher-kva", "bad"},
		{RawRecord{Name: "r3---sn.bücher.example.test", Type: "CNAME", Content: "R3---sn.example.com"}, "r3---sn.xn--bcher-kva", "r3---sn.example.com."},
		{RawRecord{Name: "example.test", Type: "MX", Content: "."}, "@", "."},
		{RawRecord{Name: "example.test", Type: "NS", Content: "NS.Example.com"}, "@", "ns.example.com."},
		{RawRecord{Name: "example.test", Type: "ALIAS", Content: "example.com."}, "@", "example.com."},
		{RawRecord{Name: "1.example.test", Type: "PTR", Content: "host.example.com"}, "1", "host.example.com."},
		{RawRecord{Name: "_a._tcp.example.test", Type: "SRV", Content: "0 0 ."}, "_a._tcp", "0 0 ."},
		{RawRecord{Name: "_b._tcp.example.test", Type: "SRV", Content: "5 5060 sip.example.com."}, "_b._tcp", "5 5060 sip.example.com."},
		{RawRecord{Name: "example.test", Type: "SOA", Content: "ns.example.com admin.example.com 1"}, "@", "ns.example.com admin.example.com 1"},
		{RawRecord{Name: "x.example.test", Type: "CNAME", Content: "two words"}, "x", "two words"},
		{RawRecord{Name: "v6.example.test", Type: "AAAA", Content: "2001:0db8:0:0::1"}, "v6", "2001:db8::1"},
	} {
		test.raw.ID = "1"
		record, err := FromAPI("example.test.", test.raw)
		if err != nil || record.Name != test.wantName || record.Value != test.wantValue {
			t.Errorf("%s %s: got %q %q, err=%v", test.raw.Name, test.raw.Type, record.Name, record.Value, err)
		}
	}
}

func TestFromAPIRefusesUnusableRecords(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]RawRecord{
		"no ID":        {Name: "example.test", Type: "A"},
		"no type":      {ID: "1", Name: "example.test"},
		"outside zone": {ID: "1", Name: "example.com", Type: "A"},
		"suffix only":  {ID: "1", Name: "notexample.test", Type: "A"},
		"empty label":  {ID: "1", Name: ".example.test", Type: "A"},
		"priority":     {ID: "1", Name: "example.test", Type: "MX", Priority: 65536},
	} {
		if record, err := FromAPI("example.test.", raw); err == nil {
			t.Errorf("%s: accepted %#v", name, record)
		}
	}
}

func TestFromAPIReadsRedirectSettings(t *testing.T) {
	t.Parallel()
	var raw RawRecord
	if err := json.Unmarshal([]byte(`{"id":"1","name":"go.example.test","type":"URL",
		"content":"https://www.example.com/","ttl":3600,"prio":0,"urlAppend":true,
		"urlRedirectType":"FRAME","urlRedirectTitle":"Title","urlRedirectDescription":"D",
		"urlRedirectKeywords":"K","urlRedirectFavIcon":"https://www.example.com/f.ico"}`), &raw); err != nil {
		t.Fatal(err)
	}
	record, err := FromAPI("example.test.", raw)
	want := Redirect{"FRAME", true, "Title", "D", "K", "https://www.example.com/f.ico"}
	if err != nil || record.Redirect == nil || *record.Redirect != want {
		t.Fatalf("unexpected redirect %#v, err=%v", record.Redirect, err)
	}
}

func FuzzFromAPI(f *testing.F) {
	f.Add("*.example.test", "CNAME", "Target.example.com")
	f.Add("r3---sn.example.test", "SRV", "5 5060 sip..")
	f.Add("é_.example.test.", "MX", ".")
	f.Add("a。b.example.test", "AAAA", "fe80::1%eth0")
	f.Fuzz(func(t *testing.T, name, recordType, content string) {
		record, err := FromAPI("example.test.", RawRecord{
			ID: "1", Name: name, Type: recordType, Content: content, TTL: 1,
		})
		if err != nil {
			return
		}
		again, err := FromAPI("example.test.", RawRecord{
			ID: "1", Name: record.FQDN, Type: record.Type, Content: record.Value, TTL: 1,
		})
		if err != nil || again.Name != record.Name || again.FQDN != record.FQDN || again.Value != record.Value {
			t.Fatalf("not stable: %#v, then %#v, err=%v", record, again, err)
		}
	})
}

func TestWildcardNames(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]string{
		"*": "*", "*.sub": "*.sub", "*.example.test": "*", "*.example.test.": "*",
		"*.SUB.example.test.": "*.sub", "*.Bücher": "*.xn--bcher-kva", "*._tcp": "*._tcp",
	} {
		name, fqdn, err := NormalizeInputName(input, "example.test.")
		if err != nil || name != want || fqdn != want+".example.test." {
			t.Errorf("%q: got %q %q, err=%v", input, name, fqdn, err)
		}
	}
	for _, input := range []string{
		"foo.*", "*foo", "a.*.b", "**", "*.", "*.*", "*..", "*.example.com.",
		"*." + strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." +
			strings.Repeat("c", 60) + "." + strings.Repeat("d", 56),
	} {
		if name, _, err := NormalizeInputName(input, "example.test."); err == nil {
			t.Errorf("accepted %q as %q", input, name)
		}
	}
}

// The accepted values were stored unchanged by INWX OT&E. The refused ones
// came back different.
func TestTextValues(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"v=spf1 -all", `a\"b`, `\"a b`, `a\\b`, `a\\\"b`, `a\;b`, "a;b", "a  b", "'a'", "café ü",
		`"a" "b"`, `"a" "b" "c"`, `"a\"x" "b"`, strings.Repeat("x", 4000),
	} {
		if _, err := NewRecord("example.test", "www", "TXT", value, 300, nil); err != nil {
			t.Errorf("refused %q: %v", value, err)
		}
	}
	for _, value := range []string{
		"", `"a"`, `"`, `a "b"`, `"b" a`, `a"`, `"a"b"`, `"a""b"`, `"a"  "b"`, `a \"b\"`, `\"a\"`, `a\\"b`,
		"a\\", " a", "a ", "\u00a0a", "a\tb", "a\nb", "a\x00b", "a\x7fb", "a\x1b[31m", "a\xff",
	} {
		if _, err := NewRecord("example.test", "www", "TXT", value, 300, nil); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
}

func TestNullMailServer(t *testing.T) {
	t.Parallel()
	priority := uint16(0)
	record, err := NewRecord("example.test", "@", "MX", ".", 300, &priority)
	if err != nil || record.Value != "." {
		t.Fatalf("got %#v, err=%v", record, err)
	}
	if _, err := NewRecord("example.test", "www", "CNAME", ".", 300, nil); err == nil {
		t.Fatal("accepted the root as CNAME target")
	}
}

func TestRecreateAcceptsStoredFormsOnly(t *testing.T) {
	t.Parallel()
	priority := uint16(10)
	base := Record{ID: "7", Zone: "example.test.", Name: "www", FQDN: "www.example.test.", TTL: 300}
	with := func(recordType, value string, priority *uint16) Record {
		record := base
		record.Type, record.Value, record.Priority = recordType, value, priority
		return record
	}
	for _, record := range []Record{
		with("A", "192.0.2.1", nil), with("CNAME", "a_b.example.com.", nil),
		with("MX", "mail_host.example.com.", &priority), with("MX", ".", &priority), with("TXT", "text", nil),
	} {
		created, err := Recreate(record)
		if err != nil || created.ID != "" || created.Value != record.Value {
			t.Errorf("%s %q: got %#v, err=%v", record.Type, record.Value, created, err)
		}
	}
	// The name of a record that was once created without a trailing dot.
	doubled := with("A", "192.0.2.1", nil)
	doubled.Name, doubled.FQDN = "www.example.test", "www.example.test.example.test."
	if created, err := Recreate(doubled); err != nil || created.FQDN != doubled.FQDN {
		t.Errorf("got %#v, err=%v", created, err)
	}
	lowTTL, badName := with("A", "192.0.2.1", nil), with("A", "192.0.2.1", nil)
	lowTTL.TTL = 60
	badName.Name, badName.FQDN = "foo.*", "foo.*.example.test."
	for _, record := range []Record{
		lowTTL, badName, with("NS", "ns.example.com.", nil), with("A", "bad", nil),
		with("A", "192.0.2.1", &priority), with("MX", "mail.example.com.", nil),
		with("MX", "mail.example.com", &priority), with("CNAME", "two words", nil), with("TXT", `a \"b\`, nil),
	} {
		if created, err := Recreate(record); err == nil {
			t.Errorf("accepted %#v", created)
		}
	}
}
