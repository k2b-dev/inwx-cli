package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/k2b-dev/inwx-cli/internal/dns"
	"github.com/k2b-dev/inwx-cli/internal/inwx"
	"github.com/k2b-dev/inwx-cli/internal/mutation"
)

type optionalString struct {
	value string
	set   bool
}

func (value *optionalString) String() string { return value.value }
func (value *optionalString) Set(input string) error {
	value.value, value.set = input, true
	return nil
}

type optionalInt struct {
	value int
	set   bool
}

func (value *optionalInt) String() string { return strconv.Itoa(value.value) }
func (value *optionalInt) Set(input string) error {
	parsed, err := strconv.Atoi(input)
	if err != nil {
		return err
	}
	value.value, value.set = parsed, true
	return nil
}

type mutationFlags struct {
	id         string
	recordType string
	name       optionalString
	value      optionalString
	valueFile  optionalString
	valueStdin bool
	ttl        optionalInt
	priority   optionalInt
	expect     string
	apply      bool
}

type mutationOutput struct {
	Operation     string      `json:"operation"`
	Zone          string      `json:"zone"`
	Before        *dns.Record `json:"before"`
	After         *dns.Record `json:"after"`
	Expect        string      `json:"expect"`
	Applied       bool        `json:"applied"`
	Verified      bool        `json:"verified"`
	Recovered     bool        `json:"recovered"`
	Final         *dns.Record `json:"final"`
	DeletedID     string      `json:"deleted_id,omitempty"`
	Authoritative struct {
		FQDN string `json:"fqdn"`
		Type string `json:"type"`
	} `json:"authoritative_verification"`
}

// rereadTimeout limits the check after a write. It is independent of the
// command deadline, which may be the reason why the outcome is unclear.
const rereadTimeout = 10 * time.Second

func (run *invocation) mutateRecord(parent context.Context, operation string, args []string) *commandError {
	usage := map[string]string{"create": usageCreate, "update": usageUpdate, "delete": usageDelete}[operation]
	flags, positional, err := parseMutationFlags(operation, args)
	if errors.Is(err, flag.ErrHelp) {
		run.usage(usage)
		return nil
	}
	if err != nil {
		return usageError(err)
	}
	if len(positional) != 1 {
		return usageError(fmt.Errorf("usage: inwx dns records %s <zone>", operation))
	}
	zone, err := dns.NormalizeZone(positional[0])
	if err != nil {
		return usageError(err)
	}

	ctx, cancel := run.deadline(parent)
	defer cancel()
	value, err := readMutationValue(ctx, flags, run.options.Stdin)
	if ctx.Err() != nil {
		return classify(fmt.Errorf("wait for --value-stdin: %w", ctx.Err()))
	}
	if err != nil {
		return usageError(err)
	}
	request, err := newMutationRequest(operation, zone, flags, value)
	if err != nil {
		return usageError(err)
	}

	client, failure := run.connect(ctx)
	if failure != nil {
		return failure
	}
	defer logout(client)
	records, err := client.ListRecords(ctx, zone)
	if err != nil {
		return classify(err)
	}
	plan, err := request.plan(run.target(), records)
	if err != nil {
		return classifyMutation(err)
	}
	output := mutationOutput{
		Operation: plan.Operation,
		Zone:      plan.Zone,
		Before:    plan.Before,
		After:     plan.After,
		Expect:    plan.Expect,
	}
	subject := plan.After
	if subject == nil {
		subject = plan.Before
	}
	output.Authoritative.FQDN = subject.FQDN
	output.Authoritative.Type = subject.Type

	if !flags.apply {
		return run.writeMutation(output)
	}
	if !mutation.ExpectMatches(flags.expect, plan.Expect) {
		return conflictError(errors.New("state changed since preview; run a fresh preview"))
	}
	if plan.Noop {
		output.Verified = true
		output.Final = plan.Before
		return run.writeMutation(output)
	}
	if err := ctx.Err(); err != nil {
		return classify(err)
	}

	id, submitErr := submitMutation(ctx, client, plan)
	if submitErr != nil && inwx.Rejected(submitErr) {
		failure := classify(submitErr)
		failure.Message = redactText(failure.Message, *subject)
		failure.AfterWrite = true
		return failure
	}
	records, readErr := run.reread(ctx, client, zone)
	verified, final := false, (*dns.Record)(nil)
	if readErr == nil {
		verified, final = verifyMutation(plan, records, id)
	}
	if !verified {
		return unverifiedMutation(submitErr, readErr, *subject)
	}
	if final != nil {
		id = final.ID
	}
	if errors.Is(parent.Err(), context.Canceled) {
		return verificationError(fmt.Errorf("the change to record ID %s was applied and verified", id))
	}
	output.Applied = true
	output.Verified = true
	output.Recovered = submitErr != nil
	output.Final = final
	if operation == "delete" {
		output.DeletedID = plan.Before.ID
	}
	return run.writeMutation(output)
}

func (run *invocation) target() mutation.Target {
	return mutation.Target{
		Environment: run.environment.Name,
		Account:     run.credentials.Username,
	}
}

// reread checks the state after a write even when the command was interrupted
// or ran out of time.
func (run *invocation) reread(ctx context.Context, client *inwx.Client, zone string) ([]dns.Record, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rereadTimeout)
	defer cancel()
	return client.ListRecords(ctx, zone)
}

// redactText hides TXT values, which may be secret, when INWX repeats them.
func redactText(message string, subject dns.Record) string {
	if subject.Type != "TXT" {
		return message
	}
	return redact(message, subject.Value)
}

// unverifiedMutation says exactly what is known when the requested state was
// not observed after a write.
func unverifiedMutation(submitErr, readErr error, subject dns.Record) *commandError {
	var result *commandError
	switch {
	case submitErr != nil && readErr != nil:
		result = verificationError(fmt.Errorf(
			"outcome unknown, read the zone before retrying: %w; re-read failed: %w", submitErr, readErr))
	case submitErr != nil:
		result = verificationError(fmt.Errorf(
			"outcome unknown, read the zone before retrying: %w; the requested state was not observed", submitErr))
	case readErr != nil:
		result = verificationError(fmt.Errorf("INWX accepted the change, but the re-read failed: %w", readErr))
	default:
		result = verificationError(errors.New(
			"INWX accepted the change, but the requested state was not observed"))
	}
	result.Message = redactText(result.Message, subject)
	return result
}

func parseMutationFlags(operation string, args []string) (mutationFlags, []string, error) {
	var result mutationFlags
	flags := newFlagSet("records " + operation)
	flags.StringVar(&result.id, "id", "", "")
	flags.StringVar(&result.recordType, "type", "", "")
	flags.Var(&result.name, "name", "")
	flags.Var(&result.value, "value", "")
	flags.Var(&result.valueFile, "value-file", "")
	flags.BoolVar(&result.valueStdin, "value-stdin", false, "")
	flags.Var(&result.ttl, "ttl", "")
	flags.Var(&result.priority, "priority", "")
	flags.StringVar(&result.expect, "expect", "", "")
	flags.BoolVar(&result.apply, "apply", false, "")
	positional, err := parseArgs(flags, args, 1)
	if err != nil {
		return result, nil, err
	}
	if err := validateExpect(result.apply, result.expect); err != nil {
		return result, nil, err
	}
	return result, positional, validateMutationFlags(operation, result)
}

func validateExpect(apply bool, expect string) error {
	if apply && expect == "" {
		return errors.New("--apply requires --expect from a fresh preview")
	}
	if !apply && expect != "" {
		return errors.New("--expect is only valid with --apply")
	}
	return nil
}

func validateMutationFlags(operation string, result mutationFlags) error {
	switch operation {
	case "create":
		if result.id != "" {
			return errors.New("--id is not valid for create")
		}
		if result.recordType == "" || !result.name.set {
			return errors.New("create requires --type and --name")
		}
	case "update":
		if result.id == "" {
			return errors.New("update requires --id")
		}
		if result.recordType != "" {
			return errors.New("--type is not valid for update")
		}
		if !result.name.set && !result.value.set && !result.valueFile.set &&
			!result.valueStdin && !result.ttl.set && !result.priority.set {
			return errors.New("update requires at least one changed field")
		}
	case "delete":
		if result.id == "" {
			return errors.New("delete requires --id")
		}
		if result.recordType != "" || result.name.set || result.value.set ||
			result.valueFile.set || result.valueStdin || result.ttl.set || result.priority.set {
			return errors.New("delete only accepts --id, --expect, and --apply")
		}
	}
	return nil
}

// readMutationValue returns nil when no value source was given.
func readMutationValue(ctx context.Context, flags mutationFlags, stdin io.Reader) (*string, error) {
	sources := 0
	for _, set := range []bool{flags.value.set, flags.valueFile.set, flags.valueStdin} {
		if set {
			sources++
		}
	}
	if sources > 1 {
		return nil, errors.New("--value, --value-file, and --value-stdin are mutually exclusive")
	}
	if sources == 0 {
		return nil, nil
	}
	if flags.value.set {
		return &flags.value.value, nil
	}
	reader := stdin
	if flags.valueFile.set {
		file, err := openRegularFile(flags.valueFile.value)
		if err != nil {
			return nil, fmt.Errorf("--value-file: %w", err)
		}
		defer file.Close()
		reader = file
	} else if reader == nil {
		reader = os.Stdin
	}
	content, err := readAll(ctx, io.LimitReader(reader, maxValueSize+1))
	if err != nil {
		return nil, fmt.Errorf("read record value: %w", err)
	}
	if len(content) > maxValueSize {
		return nil, errors.New("record value exceeds 64 KiB")
	}
	value := strings.TrimSuffix(string(content), "\n")
	value = strings.TrimSuffix(value, "\r")
	return &value, nil
}

const maxValueSize = 64 << 10

func openRegularFile(path string) (*os.File, error) {
	// Check first: opening a named pipe would block.
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.Open(path)
}

// readAll stops waiting when ctx ends. A blocked read on standard input
// cannot be cancelled, so its goroutine ends with the process.
func readAll(ctx context.Context, reader io.Reader) ([]byte, error) {
	type result struct {
		content []byte
		err     error
	}
	done := make(chan result, 1)
	go func() {
		content, err := io.ReadAll(reader)
		done <- result{content, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case read := <-done:
		return read.content, read.err
	}
}

// mutationRequest is the validated input of one mutation. It is built before
// the login, so that wrong input never causes a request.
type mutationRequest struct {
	operation string
	zone      string
	id        string
	create    dns.Record
	changes   dns.Changes
}

func newMutationRequest(operation, zone string, flags mutationFlags, value *string) (mutationRequest, error) {
	request := mutationRequest{operation: operation, zone: zone, id: flags.id}
	priority, err := priorityPointer(flags.priority)
	if err != nil {
		return request, err
	}
	switch operation {
	case "create":
		if value == nil {
			return request, errors.New("create requires exactly one value source")
		}
		ttl := 3600
		if flags.ttl.set {
			ttl = flags.ttl.value
		}
		request.create, err = dns.NewRecord(zone, flags.name.value, flags.recordType, *value, ttl, priority)
	case "update":
		request.changes = dns.Changes{Value: value, Priority: priority}
		if flags.name.set {
			request.changes.Name = &flags.name.value
		}
		if flags.ttl.set {
			request.changes.TTL = &flags.ttl.value
		}
		err = request.changes.Validate(zone)
	}
	return request, err
}

func (request mutationRequest) plan(target mutation.Target, records []dns.Record) (mutation.Plan, error) {
	switch request.operation {
	case "create":
		return mutation.Create(target, records, request.create)
	case "update":
		return mutation.Update(target, records, request.id, request.changes)
	default:
		return mutation.Delete(target, records, request.zone, request.id)
	}
}

func priorityPointer(value optionalInt) (*uint16, error) {
	if !value.set {
		return nil, nil
	}
	if value.value < 0 || value.value > 65535 {
		return nil, errors.New("priority must be between 0 and 65535")
	}
	priority := uint16(value.value)
	return &priority, nil
}

func submitMutation(ctx context.Context, client *inwx.Client, plan mutation.Plan) (string, error) {
	switch plan.Operation {
	case "create":
		return client.CreateRecord(ctx, *plan.After)
	case "update":
		return plan.After.ID, client.UpdateRecord(ctx, *plan.Before, *plan.After)
	default:
		return plan.Before.ID, client.DeleteRecord(ctx, plan.Before.ID)
	}
}

func verifyMutation(plan mutation.Plan, records []dns.Record, createdID string) (bool, *dns.Record) {
	switch plan.Operation {
	case "create":
		if createdID != "" {
			final, ok := mutation.VerifyCreate(records, createdID, *plan.After)
			return ok, final
		}
		final, ok := mutation.RecoverCreate(records, *plan.After)
		return ok, final
	case "update":
		final, ok := mutation.VerifyUpdate(records, *plan.After)
		return ok, final
	default:
		return mutation.VerifyDelete(records, plan.Before.ID), nil
	}
}

func classifyMutation(err error) *commandError {
	var conflict *mutation.ConflictError
	if errors.As(err, &conflict) {
		return conflictError(err)
	}
	return usageError(err)
}

func (run *invocation) writeMutation(output mutationOutput) *commandError {
	var failure *commandError
	if run.global.json {
		failure = run.writeSuccess("dns.records."+output.Operation, output)
	} else {
		_, _ = fmt.Fprintf(run.stdout,
			"Operation: %s\nZone: %s\nBefore: %s\nAfter: %s\nExpect: %s\nApplied: %t\nVerified: %t\n",
			output.Operation, output.Zone, plainJSON(output.Before), plainJSON(output.After),
			output.Expect, output.Applied, output.Verified,
		)
		_, _ = fmt.Fprintf(run.stdout,
			"Authoritative verification: query %s %s in %s after DNS propagation\n",
			output.Authoritative.Type, output.Authoritative.FQDN, run.environment.Name,
		)
		if output.Applied {
			_, _ = fmt.Fprintf(run.stdout, "Recovered: %t\nFinal: %s\n", output.Recovered, plainJSON(output.Final))
		}
		if run.stdout.err != nil {
			failure = outputError(run.stdout.err)
		}
	}
	return afterApply(failure, output.Applied)
}

// afterApply keeps a lost result from looking like a failed change.
func afterApply(failure *commandError, applied bool) *commandError {
	if failure != nil && applied {
		failure.Message = "the change was applied and verified, but its result could not be written: " +
			failure.Message
		failure.AfterWrite = true
	}
	return failure
}
