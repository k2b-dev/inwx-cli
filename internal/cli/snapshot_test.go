package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func snapshotServer(t *testing.T) (*mutationServer, Options) {
	t.Helper()
	state := newMutationServer(t)
	t.Cleanup(state.server.Close)
	state.zones = []string{"example.test", "example.net"}
	state.records = append(state.records,
		mutableRecord{ID: "2", Name: "example.test", Type: "SOA", Content: "ns.example.com admin.example.com 1", TTL: 86400},
		mutableRecord{ID: "3", Name: "example.test", Type: "NS", Content: "ns.example.com", TTL: 86400},
		mutableRecord{ID: "4", Name: "example.test", Type: "MX", Content: "mail.example.com", TTL: 3600, Prio: 10},
		mutableRecord{ID: "5", Name: "www.example.test", Type: "A", Content: "192.0.2.1", TTL: 3600},
		mutableRecord{ID: "6", Name: "example.net", Type: "A", Content: "192.0.2.2", TTL: 3600},
	)
	options := testOptions(state.server.URL)
	options.Now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC) }
	return state, options
}

func otherIDs(state *mutationServer) {
	for index := range state.records {
		state.records[index].ID = "9" + state.records[index].ID
	}
}

func runText(t *testing.T, options Options, wantExit int, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	exit := Run(context.Background(), append([]string{"--environment", "ote"}, args...), &stdout, &stderr, options)
	if exit != wantExit {
		t.Fatalf("%v: exit=%d, want %d; stdout=%q stderr=%q", args, exit, wantExit, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func exportFile(t *testing.T, options Options, args ...string) string {
	t.Helper()
	content := runText(t, options, 0, append([]string{"dns", "export"}, args...)...)
	path := filepath.Join(t.TempDir(), "export.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExportUsesOneLoginForAllZones(t *testing.T) {
	t.Parallel()
	state, options := snapshotServer(t)
	content := runText(t, options, 0, "dns", "export", "--all")
	var envelope struct {
		Command     string `json:"command"`
		Environment string `json:"environment"`
		Data        struct {
			ExportedAt string `json:"exported_at"`
			Zones      []struct {
				Name    string       `json:"name"`
				Records []recordJSON `json:"records"`
			} `json:"zones"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(content), &envelope); err != nil {
		t.Fatal(err)
	}
	zones := envelope.Data.Zones
	if envelope.Command != "dns.export" || envelope.Environment != "ote" ||
		envelope.Data.ExportedAt != "2026-01-02T03:04:05Z" || len(zones) != 2 ||
		zones[0].Name != "example.net." || len(zones[0].Records) != 1 || len(zones[1].Records) != 5 {
		t.Fatalf("unexpected export %s", content)
	}
	if state.calls["account.login"] != 1 || state.calls["nameserver.info"] != 2 {
		t.Fatalf("unexpected calls %v", state.calls)
	}
	if strings.Contains(content, "operator") {
		t.Fatal("the account name reached the export")
	}
	if compact := runText(t, options, 0, "--json", "dns", "export", "example.net"); strings.Count(compact, "\n") != 1 {
		t.Fatalf("--json must be one line: %q", compact)
	}
}

func TestExportIsCompleteOrFails(t *testing.T) {
	t.Parallel()
	state, options := snapshotServer(t)
	failed := runFailure(t, context.Background(),
		[]string{"--json", "--environment", "ote", "dns", "export", "example.test", "example.org"}, options, 4)
	if !strings.Contains(failed.Message, "example.org.") {
		t.Fatalf("the message does not name the zone: %#v", failed)
	}
	state.intercept = func(method string, writer http.ResponseWriter, _ *http.Request) bool {
		if method != "nameserver.info" || state.count(method) < 2 {
			return false
		}
		writer.WriteHeader(http.StatusInternalServerError)
		return true
	}
	failed = runFailure(t, context.Background(),
		[]string{"--json", "--environment", "ote", "dns", "export", "--all"}, options, 4)
	if !strings.Contains(failed.Message, "example.test.") {
		t.Fatalf("the message does not name the zone: %#v", failed)
	}
}

type deadlineRecorder struct{ deadlines []time.Time }

func (recorder *deadlineRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	deadline, _ := request.Context().Deadline()
	recorder.deadlines = append(recorder.deadlines, deadline)
	time.Sleep(time.Millisecond)
	return http.DefaultTransport.RoundTrip(request)
}

func TestExportGivesEachZoneItsOwnDeadline(t *testing.T) {
	t.Parallel()
	_, options := snapshotServer(t)
	recorder := &deadlineRecorder{}
	options.HTTPClient = &http.Client{Transport: recorder}
	runText(t, options, 0, "dns", "export", "--all")
	// login, zone list, two zones, logout
	deadlines := recorder.deadlines
	if len(deadlines) != 5 || !deadlines[1].Equal(deadlines[0]) ||
		!deadlines[2].After(deadlines[1]) || !deadlines[3].After(deadlines[2]) {
		t.Fatalf("unexpected deadlines %v", deadlines)
	}
}

func TestExportNeedsExactlyOneSelection(t *testing.T) {
	t.Parallel()
	_, options := snapshotServer(t)
	for _, args := range [][]string{{}, {"example.test", "--all"}, {"bad zone"}} {
		runText(t, options, 2, append([]string{"dns", "export"}, args...)...)
	}
}

func TestDiffReportsEveryKindOfDifference(t *testing.T) {
	t.Parallel()
	state, options := snapshotServer(t)
	path := exportFile(t, options, "--all")

	// The same data in another account has other IDs and another SOA serial.
	otherIDs(state)
	state.records[1].Content = "ns.example.com admin.example.com 2"
	if output := runText(t, options, 0, "dns", "diff", path); strings.Count(output, "identical") != 2 {
		t.Fatalf("unexpected output %q", output)
	}

	state.records[0].TTL = 300
	state.records[4].Name = "web.example.test"
	state.zones = []string{"example.test"}
	output := runText(t, options, 1, "--json", "dns", "diff", path)
	var envelope struct {
		OK   bool `json:"ok"`
		Data struct {
			Identical bool `json:"identical"`
			Zones     []struct {
				Zone    string            `json:"zone"`
				Status  string            `json:"status"`
				Missing []json.RawMessage `json:"missing"`
				Extra   []json.RawMessage `json:"extra"`
				Changed []json.RawMessage `json:"changed"`
			} `json:"zones"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	zones := envelope.Data.Zones
	if !envelope.OK || envelope.Data.Identical || len(zones) != 2 ||
		zones[0].Status != "missing" || len(zones[0].Missing) != 1 ||
		zones[1].Status != "different" || len(zones[1].Missing) != 1 ||
		len(zones[1].Extra) != 1 || len(zones[1].Changed) != 1 {
		t.Fatalf("unexpected diff %s", output)
	}
	text := runText(t, options, 1, "dns", "diff", path, "example.test")
	for _, want := range []string{"- missing  www A 3600 192.0.2.1", "+ extra    web A", "~ saved    keep TXT 3600", "~ current  keep TXT 300"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %q", want, text)
		}
	}
	if strings.Contains(text, "example.net") {
		t.Error("an unselected zone was compared")
	}
}

func TestSnapshotFileIsCheckedBeforeTheLogin(t *testing.T) {
	t.Parallel()
	state, options := snapshotServer(t)
	path := exportFile(t, options, "--all")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	damaged := filepath.Join(t.TempDir(), "damaged.json")
	if err := os.WriteFile(damaged, content[:len(content)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	before := state.calls["account.login"]
	for _, args := range [][]string{
		{"dns", "diff"},
		{"dns", "diff", damaged},
		{"dns", "diff", filepath.Dir(path)},
		{"dns", "diff", path, "example.org"},
		{"--environment", "production", "dns", "diff", path},
		{"--environment", "production", "dns", "restore", path, "example.test"},
		{"dns", "restore", damaged, "example.test"},
		{"dns", "restore", path},
		{"dns", "restore", path, "example.org"},
		{"dns", "restore", path, "example.test", "--apply"},
	} {
		runText(t, options, 2, args...)
	}
	if state.calls["account.login"] != before {
		t.Fatal("INWX was contacted")
	}
}

type restoreResult struct {
	Expect    string            `json:"expect"`
	Applied   bool              `json:"applied"`
	Verified  bool              `json:"verified"`
	Recovered bool              `json:"recovered"`
	Create    []json.RawMessage `json:"create"`
	Created   []recordJSON      `json:"created"`
	Skipped   []json.RawMessage `json:"skipped"`
	Changed   []json.RawMessage `json:"changed"`
	Extra     []json.RawMessage `json:"extra"`
}

func runRestore(t *testing.T, options Options, path string, args ...string) restoreResult {
	t.Helper()
	output := runText(t, options, 0, append([]string{"--json", "dns", "restore", path, "example.test"}, args...)...)
	var envelope struct {
		Command string        `json:"command"`
		Data    restoreResult `json:"data"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil || envelope.Command != "dns.restore" {
		t.Fatalf("decode %q: %v", output, err)
	}
	return envelope.Data
}

// restoreCase exports a zone and then removes TXT, MX, and A records from it.
func restoreCase(t *testing.T) (*mutationServer, Options, string, restoreResult) {
	t.Helper()
	state, options := snapshotServer(t)
	path := exportFile(t, options, "example.test")
	state.records = []mutableRecord{
		{ID: "92", Name: "example.test", Type: "SOA", Content: "ns.example.com admin.example.com 9", TTL: 86400},
		{ID: "97", Name: "new.example.test", Type: "A", Content: "192.0.2.9", TTL: 3600},
	}
	preview := runRestore(t, options, path)
	if preview.Applied || state.mutations != 0 || len(preview.Create) != 3 ||
		len(preview.Skipped) != 1 || len(preview.Extra) != 1 {
		t.Fatalf("unexpected preview %#v", preview)
	}
	return state, options, path, preview
}

func TestRestoreCreatesOnlyMissingRecords(t *testing.T) {
	t.Parallel()
	state, options, path, preview := restoreCase(t)
	result := runRestore(t, options, path, "--expect", preview.Expect, "--apply")
	if !result.Applied || !result.Verified || result.Recovered || len(result.Created) != 3 || state.mutations != 3 {
		t.Fatalf("unexpected result %#v, mutations=%d", result, state.mutations)
	}
	if state.records[1].ID != "97" || len(state.records) != 5 {
		t.Fatalf("existing records changed: %#v", state.records)
	}

	// The old token is worthless, and a new run has nothing left to do.
	runFailure(t, context.Background(), []string{"--json", "--environment", "ote",
		"dns", "restore", path, "example.test", "--expect", preview.Expect, "--apply"}, options, 5)
	again := runRestore(t, options, path)
	if len(again.Create) != 0 {
		t.Fatalf("second run is not empty: %#v", again)
	}
	again = runRestore(t, options, path, "--expect", again.Expect, "--apply")
	if again.Applied || !again.Verified || state.mutations != 3 {
		t.Fatalf("empty restore wrote something: %#v", again)
	}
}

func TestRestoreStopsAtTheFirstError(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		wantExit int
		want     string
	}{
		"refused":       {4, "created not_created not_created"},
		"unclear":       {6, "created unknown not_created"},
		"response lost": {4, "created created not_created"},
		"interrupted":   {130, "created created not_created"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state, options, path, preview := restoreCase(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			state.intercept = func(method string, writer http.ResponseWriter, _ *http.Request) bool {
				if method != "nameserver.createRecord" || state.count(method) != 2 {
					return false
				}
				switch name {
				case "refused":
					writeCLIError(t, writer, 2302, "Object exists")
				case "unclear":
					writer.WriteHeader(http.StatusBadGateway)
				default:
					return false
				}
				return true
			}
			// The second record is stored, but the client never learns that.
			state.after = func(method string, request *http.Request) {
				if method != "nameserver.createRecord" || state.count(method) != 2 {
					return
				}
				if name == "interrupted" {
					cancel()
					<-request.Context().Done()
				}
				if name == "response lost" {
					panic(http.ErrAbortHandler)
				}
			}
			failed := runFailure(t, ctx, []string{"--json", "--environment", "ote",
				"dns", "restore", path, "example.test", "--expect", preview.Expect, "--apply"}, options, test.wantExit)
			outcomes := make([]string, 0)
			for _, record := range failed.Details.Records {
				outcomes = append(outcomes, record.Outcome)
			}
			if strings.Join(outcomes, " ") != test.want || state.calls["nameserver.createRecord"] != 2 {
				t.Fatalf("got %v, failure %#v, calls %v", outcomes, failed, state.calls)
			}
		})
	}
}

func TestRestoreFailureListsRecordsForPeople(t *testing.T) {
	t.Parallel()
	state, options, path, preview := restoreCase(t)
	state.intercept = func(method string, writer http.ResponseWriter, _ *http.Request) bool {
		if method != "nameserver.createRecord" {
			return false
		}
		writer.WriteHeader(http.StatusForbidden)
		return true
	}
	var stderr bytes.Buffer
	exit := Run(context.Background(), []string{"--environment", "ote",
		"dns", "restore", path, "example.test", "--expect", preview.Expect, "--apply"}, io.Discard, &stderr, options)
	if exit != 4 || strings.Count(stderr.String(), "not_created") != 3 ||
		!strings.Contains(stderr.String(), "0 created, 3 not created, 0 unknown") {
		t.Fatalf("exit=%d stderr=%q", exit, stderr.String())
	}
}

func TestRestoreRefusesAChangedZone(t *testing.T) {
	t.Parallel()
	state, options, path, preview := restoreCase(t)
	state.records[1].TTL = 300
	runFailure(t, context.Background(), []string{"--json", "--environment", "ote",
		"dns", "restore", path, "example.test", "--expect", preview.Expect, "--apply"}, options, 5)
	if state.mutations != 0 {
		t.Fatal("a stale preview wrote records")
	}
}
