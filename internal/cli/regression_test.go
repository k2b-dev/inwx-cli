package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var recordsPrefix = []string{"--json", "--environment", "ote", "dns", "records"}

func recordsArgs(args ...string) []string {
	return append(append([]string{}, recordsPrefix...), args...)
}

type failure struct {
	Kind       string `json:"kind"`
	Message    string `json:"message"`
	APICode    int    `json:"api_code"`
	ReasonCode string `json:"reason_code"`
	Details    struct {
		Records []restoreOutcomeJSON `json:"records"`
	} `json:"details"`
}

type restoreOutcomeJSON struct {
	Outcome string `json:"outcome"`
	Record  struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"record"`
}

// runFailure expects an error envelope on stderr and nothing on stdout.
func runFailure(t *testing.T, ctx context.Context, args []string, options Options, wantExit int) failure {
	t.Helper()
	var stdout, stderr bytes.Buffer
	exit := Run(ctx, args, &stdout, &stderr, options)
	if exit != wantExit || stdout.Len() != 0 {
		t.Fatalf("exit=%d, want %d; stdout=%q stderr=%q", exit, wantExit, stdout.String(), stderr.String())
	}
	var envelope struct {
		Error failure `json:"error"`
	}
	if err := json.Unmarshal(stderr.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %q: %v", stderr.String(), err)
	}
	return envelope.Error
}

func applyArgs(t *testing.T, args []string, options Options) []string {
	t.Helper()
	preview := runMutationJSON(t, args, options)
	return append(append([]string{}, args...), "--expect", preview.Expect, "--apply")
}

// Unusual data must neither hide a zone nor block changes to other records.
func TestUnusualRecordsDoNotBlockTheZone(t *testing.T) {
	t.Parallel()
	state := newMutationServer(t)
	defer state.server.Close()
	for index, record := range []mutableRecord{
		{Name: "*.example.test", Type: "A", Content: "192.0.2.1", TTL: 3600},
		{Name: "*.sub.example.test", Type: "TXT", Content: "wild", TTL: 3600},
		{Name: "foo.*.example.test", Type: "TXT", Content: "literal", TTL: 3600},
		{Name: "r3---sn-abc.example.test", Type: "CNAME", Content: "r3---sn-abc.example.com", TTL: 3600},
		{Name: "0/25.example.test", Type: "NS", Content: "ns.example.com", TTL: 3600},
		{Name: "nomail.example.test", Type: "MX", Content: ".", TTL: 3600},
		{Name: "low.example.test", Type: "A", Content: "192.0.2.1", TTL: 60},
		{Name: "lines.example.test", Type: "TXT", Content: "a\nb\x1b[31m", TTL: 3600},
		{Name: "empty.example.test", Type: "A", Content: "", TTL: 3600},
	} {
		record.ID = string(rune('A' + index))
		state.records = append(state.records, record)
	}
	options := testOptions(state.server.URL)

	var stdout, stderr bytes.Buffer
	if exit := Run(context.Background(), recordsArgs("list", "example.test"), &stdout, &stderr, options); exit != 0 {
		t.Fatalf("list exit=%d stderr=%q", exit, stderr.String())
	}
	var listing struct {
		Data struct {
			Records []recordJSON `json:"records"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &listing); err != nil || len(listing.Data.Records) != 10 {
		t.Fatalf("got %d records, err=%v", len(listing.Data.Records), err)
	}

	update := applyArgs(t, recordsArgs("update", "example.test", "--id", "1", "--ttl", "300"), options)
	if result := runMutationJSON(t, update, options); !result.Applied || !result.Verified {
		t.Fatalf("unrelated update failed: %#v", result)
	}

	stdout.Reset()
	if exit := Run(context.Background(), []string{
		"--environment", "ote", "dns", "records", "list", "example.test",
	}, &stdout, &stderr, options); exit != 0 {
		t.Fatalf("table exit=%d", exit)
	}
	if strings.Contains(stdout.String(), "\x1b") || strings.Count(stdout.String(), "\n") != 11 {
		t.Fatalf("control characters reached the table: %q", stdout.String())
	}
}

// stoppable is a context that a test ends at an exact moment, either like an
// expired deadline or like Ctrl+C. Tests with real deadlines depend on load.
type stoppable struct {
	context.Context
	done chan struct{}
	once sync.Once
	err  error
}

func newStoppable(err error) *stoppable {
	return &stoppable{Context: context.Background(), done: make(chan struct{}), err: err}
}

func (ctx *stoppable) stop()                 { ctx.once.Do(func() { close(ctx.done) }) }
func (ctx *stoppable) Done() <-chan struct{} { return ctx.done }
func (ctx *stoppable) Err() error {
	select {
	case <-ctx.done:
		return ctx.err
	default:
		return nil
	}
}

// The write is stored, but its response comes after the deadline or Ctrl+C.
func TestLateResponseReportsTheVerifiedState(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"create", "update", "delete"} {
		for _, interrupt := range []bool{false, true} {
			name := operation + "/timeout"
			if interrupt {
				name = operation + "/interrupt"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				state := newMutationServer(t)
				defer state.server.Close()
				options := testOptions(state.server.URL)
				args := recordsArgs(operation, "example.test")
				switch operation {
				case "create":
					args = append(args, "--type", "A", "--name", "late", "--value", "192.0.2.1")
				case "update":
					args = append(args, "--id", "1", "--ttl", "300")
				case "delete":
					args = append(args, "--id", "1")
				}
				apply := applyArgs(t, args, options)
				ctx := newStoppable(context.DeadlineExceeded)
				if interrupt {
					ctx = newStoppable(context.Canceled)
				}
				state.after = func(method string, request *http.Request) {
					if method == "nameserver."+operation+"Record" {
						ctx.stop()
						<-request.Context().Done()
					}
				}

				if interrupt {
					failed := runFailure(t, ctx, apply, options, 130)
					if failed.Kind != "interrupted" || !strings.Contains(failed.Message, "applied and verified") {
						t.Fatalf("unexpected failure %#v", failed)
					}
				} else {
					var stdout, stderr bytes.Buffer
					exit := Run(ctx, apply, &stdout, &stderr, options)
					var envelope struct {
						Data mutationResult `json:"data"`
					}
					_ = json.Unmarshal(stdout.Bytes(), &envelope)
					if exit != 0 || !envelope.Data.Applied || !envelope.Data.Verified || !envelope.Data.Recovered {
						t.Fatalf("exit=%d stdout=%q stderr=%q", exit, stdout.String(), stderr.String())
					}
				}
				if state.mutations != 1 {
					t.Fatalf("mutations=%d", state.mutations)
				}
			})
		}
	}
}

// Without proof the CLI must not claim that a write failed.
func TestUnclearWriteIsReportedAsUnknown(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		status   int
		wantExit int
		wantText string
	}{
		"server error":  {http.StatusBadGateway, 6, "outcome unknown"},
		"clear refusal": {http.StatusForbidden, 4, "403"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := newMutationServer(t)
			defer state.server.Close()
			options := testOptions(state.server.URL)
			apply := applyArgs(t, recordsArgs(
				"create", "example.test", "--type", "A", "--name", "gone", "--value", "192.0.2.1",
			), options)
			state.intercept = func(method string, writer http.ResponseWriter, _ *http.Request) bool {
				if method != "nameserver.createRecord" {
					return false
				}
				writer.WriteHeader(test.status)
				return true
			}
			failed := runFailure(t, context.Background(), apply, options, test.wantExit)
			if !strings.Contains(failed.Message, test.wantText) {
				t.Fatalf("unexpected failure %#v", failed)
			}
		})
	}
}

func TestUpdateChecksAndSendsOnlyChangedFields(t *testing.T) {
	t.Parallel()
	state := newMutationServer(t)
	defer state.server.Close()
	state.records = append(state.records,
		mutableRecord{ID: "2", Name: "example.test", Type: "MX", Content: "mail_host.example.com", TTL: 3600, Prio: 10},
		mutableRecord{ID: "3", Name: "host.example.test", Type: "A", Content: "192.0.2.1", TTL: 3600, Prio: 5},
		mutableRecord{ID: "4", Name: "old.example.test", Type: "A", Content: "192.0.2.1", TTL: 60},
		mutableRecord{ID: "5", Name: "nomail.example.test", Type: "MX", Content: ".", TTL: 3600},
	)
	options := testOptions(state.server.URL)
	var sent map[string]any
	recorder := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		content, _ := io.ReadAll(request.Body)
		var call struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(content, &call)
		if call.Method == "nameserver.updateRecord" {
			sent = call.Params
		}
		request.Body = io.NopCloser(bytes.NewReader(content))
		state.handle(writer, request)
	}))
	defer recorder.Close()
	options.EndpointOverride = recorder.URL

	for id, change := range map[string][]string{
		"2": {"--ttl", "300"}, "3": {"--ttl", "300"}, "4": {"--value", "192.0.2.2"}, "5": {"--ttl", "300"},
	} {
		apply := applyArgs(t, recordsArgs(append([]string{"update", "example.test", "--id", id}, change...)...), options)
		if result := runMutationJSON(t, apply, options); !result.Verified || !result.Applied {
			t.Fatalf("record %s: %#v", id, result)
		}
		if len(sent) != 2 {
			t.Fatalf("record %s: unchanged fields were sent: %v", id, sent)
		}
	}
	for _, record := range state.records {
		if record.ID == "5" && record.Content != "." {
			t.Fatalf("null MX changed to %q", record.Content)
		}
	}
}

// INWX or JSON would store these values as something else.
func TestValuesThatWouldChangeAreRefusedBeforeTheLogin(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"invalid UTF-8":       {"--type", "TXT", "--value", "caf\xe9"},
		"IPv6 zone":           {"--type", "AAAA", "--value", "fe80::1%eth0"},
		"surrounding quotes":  {"--type", "TXT", "--value", `"v=spf1 -all"`},
		"inner quotes":        {"--type", "TXT", "--value", `a "b" c`},
		"escaped end quote":   {"--type", "TXT", "--value", `a \"b\"`},
		"open escape":         {"--type", "TXT", "--value", `a\`},
		"surrounding space":   {"--type", "TXT", "--value", " a"},
		"tab":                 {"--type", "TXT", "--value", "a\tb"},
		"empty text":          {"--type", "TXT", "--value", ""},
		"TTL above the limit": {"--type", "A", "--value", "192.0.2.1", "--ttl", "2764801"},
		"unsupported type":    {"--type", "SRV", "--value", "1 1 1 example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := newMutationServer(t)
			defer state.server.Close()
			runFailure(t, context.Background(),
				recordsArgs(append([]string{"create", "example.test", "--name", "www"}, args...)...),
				testOptions(state.server.URL), 2)
			if len(state.calls) != 0 {
				t.Fatalf("INWX was contacted: %v", state.calls)
			}
		})
	}
}

func TestOutageDuringLoginIsNotAnAuthenticationError(t *testing.T) {
	t.Parallel()
	unavailable := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer unavailable.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	hanging := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		<-request.Context().Done()
	}))
	defer hanging.Close()

	for name, endpoint := range map[string]string{
		"unavailable": unavailable.URL, "refused": closed.URL, "timeout": hanging.URL,
	} {
		t.Run(name, func(t *testing.T) {
			failed := runFailure(t, context.Background(),
				[]string{"--json", "--retries", "0", "--timeout", "1s", "auth", "check"}, testOptions(endpoint), 4)
			if failed.Kind != "api" {
				t.Fatalf("unexpected kind %q", failed.Kind)
			}
		})
	}
}

func TestEveryErrorPathRedactsCredentials(t *testing.T) {
	t.Parallel()
	const leak = "operator used credential"
	reject := func(target string, skip int) func(string, http.ResponseWriter, *http.Request) bool {
		return func(method string, writer http.ResponseWriter, _ *http.Request) bool {
			if method != target {
				return false
			}
			if skip--; skip >= 0 {
				return false
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"code": 2400, "msg": leak, "reason": leak, "reasonCode": leak,
			})
			return true
		}
	}
	cases := map[string]struct {
		method   string
		skip     int
		wantExit int
	}{
		"login":        {"account.login", 0, 3},
		"first read":   {"nameserver.info", 0, 4},
		"write":        {"nameserver.createRecord", 0, 4},
		"verification": {"nameserver.info", 1, 6},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := newMutationServer(t)
			defer state.server.Close()
			options := testOptions(state.server.URL)
			apply := applyArgs(t, recordsArgs(
				"create", "example.test", "--type", "TXT", "--name", "www", "--value", "text",
			), options)
			state.intercept = reject(test.method, test.skip)
			var stdout, stderr bytes.Buffer
			exit := Run(context.Background(), apply, &stdout, &stderr, options)
			output := stdout.String() + stderr.String()
			if exit != test.wantExit || strings.Contains(output, "operator") ||
				strings.Contains(output, "credential") || !strings.Contains(output, "[REDACTED]") {
				t.Fatalf("exit=%d output=%q", exit, output)
			}
		})
	}
}

// blockingReader behaves like an open pipe without data.
type blockingReader struct{ closed chan struct{} }

func (reader blockingReader) Read([]byte) (int, error) {
	<-reader.closed
	return 0, io.EOF
}

func TestWaitingForStandardInputCanBeStopped(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		err      error
		wantExit int
	}{
		"timeout":   {context.DeadlineExceeded, 4},
		"interrupt": {context.Canceled, 130},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader := blockingReader{closed: make(chan struct{})}
			defer close(reader.closed)
			options := testOptions("http://127.0.0.1:1")
			options.Stdin = reader
			ctx := newStoppable(test.err)
			done := make(chan int, 1)
			go func() {
				done <- Run(ctx, recordsArgs(
					"create", "example.test", "--type", "TXT", "--name", "www", "--value-stdin",
				), io.Discard, io.Discard, options)
			}()
			ctx.stop()
			select {
			case exit := <-done:
				if exit != test.wantExit {
					t.Fatalf("exit=%d, want %d", exit, test.wantExit)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("command still waits for standard input")
			}
		})
	}
}

func TestPreviewCannotBeAppliedToAnotherAccount(t *testing.T) {
	t.Parallel()
	state := newMutationServer(t)
	defer state.server.Close()
	options := testOptions(state.server.URL)
	apply := applyArgs(t, recordsArgs(
		"create", "example.test", "--type", "A", "--name", "www", "--value", "192.0.2.1",
	), options)
	lookup := options.LookupEnv
	options.LookupEnv = func(name string) (string, bool) {
		if name == "INWX_USERNAME" {
			return "another-account", true
		}
		return lookup(name)
	}
	runFailure(t, context.Background(), apply, options, 5)
	if state.mutations != 0 {
		t.Fatal("the preview of one account changed another account")
	}
}

func TestDuplicateWithOtherTTLIsAConflict(t *testing.T) {
	t.Parallel()
	state := newMutationServer(t)
	defer state.server.Close()
	runFailure(t, context.Background(), recordsArgs(
		"create", "example.test", "--type", "TXT", "--name", "keep", "--value", "Unchanged", "--ttl", "300",
	), testOptions(state.server.URL), 5)
}

func TestMisplacedGlobalFlagExplainsItself(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"auth", "check", "--json"},
		{"dns", "records", "list", "example.test", "--timeout=5s"},
	} {
		var stderr bytes.Buffer
		exit := Run(context.Background(), args, io.Discard, &stderr, testOptions("http://127.0.0.1:1"))
		if exit != 2 || !strings.Contains(stderr.String(), "global flag") {
			t.Fatalf("args=%v exit=%d stderr=%q", args, exit, stderr.String())
		}
	}
}

func TestHelpAfterOtherFlags(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"dns", "records", "list", "example.test", "--type", "A", "--help"},
		{"dns", "records", "create", "example.test", "--type", "A", "-h"},
	} {
		var stdout bytes.Buffer
		exit := Run(context.Background(), args, &stdout, io.Discard, testOptions("http://127.0.0.1:1"))
		if exit != 0 || !strings.Contains(stdout.String(), "Usage:") {
			t.Fatalf("args=%v exit=%d stdout=%q", args, exit, stdout.String())
		}
	}
}

func TestLongRetryAfterReportsTheRealCause(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Retry-After", "3600")
		writer.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	started := time.Now()
	failed := runFailure(t, context.Background(),
		[]string{"--json", "--timeout", "20s", "auth", "check"}, testOptions(server.URL), 4)
	if !strings.Contains(failed.Message, "429") || time.Since(started) > 10*time.Second {
		t.Fatalf("after %s: %#v", time.Since(started), failed)
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

func TestLostOutputIsAnError(t *testing.T) {
	t.Parallel()
	server := readOnlyServer(t)
	defer server.Close()
	for _, args := range [][]string{
		{"version"},
		{"dns", "zones", "list"},
		{"--json", "dns", "zones", "list"},
		{"dns", "records", "list", "example.test"},
	} {
		if exit := Run(context.Background(), args, fullDisk{}, io.Discard, testOptions(server.URL)); exit != 4 {
			t.Errorf("args=%v exit=%d, want 4", args, exit)
		}
	}
}

func TestTextPreviewShowsValuesUnescaped(t *testing.T) {
	t.Parallel()
	state := newMutationServer(t)
	defer state.server.Close()
	var stdout bytes.Buffer
	exit := Run(context.Background(), []string{
		"dns", "records", "create", "example.test", "--type", "TXT", "--name", "www", "--value", "<a&b>",
	}, &stdout, io.Discard, testOptions(state.server.URL))
	if exit != 0 || !strings.Contains(stdout.String(), "<a&b>") {
		t.Fatalf("exit=%d stdout=%q", exit, stdout.String())
	}
}

func TestWildcardCreateAndFilter(t *testing.T) {
	t.Parallel()
	state := newMutationServer(t)
	defer state.server.Close()
	options := testOptions(state.server.URL)
	for _, name := range []string{"*", "*.sub", "*.full.example.test."} {
		apply := applyArgs(t, recordsArgs(
			"create", "example.test", "--type", "A", "--name", name, "--value", "192.0.2.1"), options)
		if result := runMutationJSON(t, apply, options); !result.Verified {
			t.Fatalf("wildcard %q was not verified: %#v", name, result)
		}
	}
	var stdout bytes.Buffer
	exit := Run(context.Background(), recordsArgs("list", "example.test", "--name", "*"), &stdout, io.Discard, options)
	if exit != 0 || strings.Count(stdout.String(), `"id"`) != 1 {
		t.Fatalf("exit=%d stdout=%q", exit, stdout.String())
	}
}

// A success envelope without data proves nothing. It must not look like an
// empty zone, an empty account, or a finished deletion.
func TestResponseWithoutDataIsNotAnEmptyZone(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"no data":       `{"code":1000}`,
		"null data":     `{"code":1000,"resData":null}`,
		"no count":      `{"code":1000,"resData":{}}`,
		"invalid bytes": "{\"code\":1000,\"msg\":\"caf\xe9\",\"resData\":{\"count\":0,\"record\":[],\"domains\":[]}}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state, options := snapshotServer(t)
			apply := applyArgs(t, recordsArgs("delete", "example.test", "--id", "1"), options)
			broken, records := "nameserver.info", len(state.records)
			deleted := false
			state.intercept = func(method string, writer http.ResponseWriter, _ *http.Request) bool {
				if method == "nameserver.deleteRecord" {
					deleted = true
					writer.WriteHeader(http.StatusBadGateway)
					return true
				}
				if method != broken || (broken == "nameserver.info" && !deleted) {
					return false
				}
				_, _ = io.WriteString(writer, body)
				return true
			}
			failed := runFailure(t, context.Background(), apply, options, 6)
			if !strings.Contains(failed.Message, "outcome unknown") || len(state.records) != records {
				t.Fatalf("unexpected failure %#v", failed)
			}
			export := []string{"--json", "--environment", "ote", "dns", "export", "--all"}
			runFailure(t, context.Background(), export, options, 4)
			broken = "nameserver.list"
			runFailure(t, context.Background(), export, options, 4)
		})
	}
}

// Ctrl+C after INWX confirmed the write still exits 130 and names the result.
func TestInterruptDuringTheCheckNamesTheResult(t *testing.T) {
	t.Parallel()
	stopAtCheck := func(state *mutationServer, ctx *stoppable) {
		state.intercept = func(method string, _ http.ResponseWriter, _ *http.Request) bool {
			if method == "nameserver.info" && state.count("nameserver.createRecord") > 0 {
				ctx.stop()
			}
			return false
		}
	}

	state := newMutationServer(t)
	defer state.server.Close()
	options := testOptions(state.server.URL)
	apply := applyArgs(t, recordsArgs(
		"create", "example.test", "--type", "A", "--name", "www", "--value", "192.0.2.1"), options)
	ctx := newStoppable(context.Canceled)
	stopAtCheck(state, ctx)
	failed := runFailure(t, ctx, apply, options, 130)
	if !strings.Contains(failed.Message, "applied and verified") {
		t.Fatalf("unexpected failure %#v", failed)
	}

	state, options, path, preview := restoreCase(t)
	ctx = newStoppable(context.Canceled)
	stopAtCheck(state, ctx)
	failed = runFailure(t, ctx, []string{"--json", "--environment", "ote",
		"dns", "restore", path, "example.test", "--expect", preview.Expect, "--apply"}, options, 130)
	if !strings.Contains(failed.Message, "3 created, 0 not created, 0 unknown") {
		t.Fatalf("unexpected failure %#v", failed)
	}
}

func TestTextResultShowsTheStoredRecord(t *testing.T) {
	t.Parallel()
	state := newMutationServer(t)
	defer state.server.Close()
	options := testOptions(state.server.URL)
	args := []string{"create", "example.test", "--type", "A", "--name", "www", "--value", "192.0.2.1"}
	apply := applyArgs(t, recordsArgs(args...), options)
	var stdout bytes.Buffer
	exit := Run(context.Background(), apply[1:], &stdout, io.Discard, options)
	id := state.records[len(state.records)-1].ID
	if exit != 0 || !strings.Contains(stdout.String(), "Recovered: false\nFinal: {\"id\":\""+id+"\"") {
		t.Fatalf("exit=%d stdout=%q", exit, stdout.String())
	}
}

// An unset shell variable must not silently drop the requested value.
func TestEmptyValueFileIsAnError(t *testing.T) {
	t.Parallel()
	failed := runFailure(t, context.Background(), recordsArgs(
		"update", "example.test", "--id", "1", "--ttl", "300", "--value-file", ""), testOptions("http://127.0.0.1:1"), 2)
	if !strings.Contains(failed.Message, "--value-file") {
		t.Fatalf("unexpected failure %#v", failed)
	}
}

func TestEarlyErrorsNameTheCommand(t *testing.T) {
	t.Parallel()
	for wantExit, globals := range map[int][]string{
		2: {"--json", "--timeout", "0s"},
		3: {"--json", "--environment", "bad"},
	} {
		var stderr bytes.Buffer
		exit := Run(context.Background(), append(globals, "dns", "zones", "list"), io.Discard, &stderr, testOptions(""))
		if exit != wantExit || !strings.Contains(stderr.String(), `"command":"dns.zones.list"`) {
			t.Errorf("%v: exit=%d stderr=%q", globals, exit, stderr.String())
		}
	}
}
