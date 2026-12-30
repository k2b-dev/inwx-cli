package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/k2b-dev/inwx-cli/internal/dns"
	"github.com/k2b-dev/inwx-cli/internal/inwx"
	"github.com/k2b-dev/inwx-cli/internal/mutation"
	"github.com/k2b-dev/inwx-cli/internal/snapshot"
)

func (run *invocation) export(parent context.Context, args []string) *commandError {
	var all bool
	flags := newFlagSet("export")
	flags.BoolVar(&all, "all", false, "")
	names, err := parseArgs(flags, args, len(args))
	if errors.Is(err, flag.ErrHelp) {
		run.usage(usageExport)
		return nil
	}
	if err != nil {
		return usageError(err)
	}
	if all == (len(names) > 0) {
		return usageError(errors.New("export requires either zone names or --all"))
	}
	selected, err := normalizeZones(names)
	if err != nil {
		return usageError(err)
	}

	client, zones, failure := run.connectAndListZones(parent)
	if failure != nil {
		return failure
	}
	defer logout(client)
	if !all {
		zones, err = pickZones(zones, selected)
		if err != nil {
			return classify(err)
		}
	}

	data := snapshot.Data{
		ExportedAt: run.options.Now().UTC().Truncate(time.Second),
		Zones:      make([]snapshot.Zone, 0, len(zones)),
	}
	for _, zone := range zones {
		records, err := run.readZone(parent, client, zone.Name)
		if err != nil {
			return classify(fmt.Errorf("zone %s: %w", zone.Name, err))
		}
		data.Zones = append(data.Zones, snapshot.Zone{Name: zone.Name, Type: zone.Type, Records: records})
	}
	if run.global.json {
		return run.writeSuccess(snapshot.Command, data)
	}
	// One value per line keeps a stored export readable and easy to compare.
	encoder := json.NewEncoder(run.stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(run.envelope(snapshot.Command, data)); err != nil {
		return outputError(err)
	}
	return nil
}

const (
	zoneIdentical = "identical"
	zoneDifferent = "different"
	zoneMissing   = "missing"
)

type zoneDiff struct {
	Zone   string `json:"zone"`
	Status string `json:"status"`
	snapshot.Difference
}

func (run *invocation) diff(parent context.Context, args []string) *commandError {
	positional, err := parseArgs(newFlagSet("diff"), args, len(args))
	if errors.Is(err, flag.ErrHelp) {
		run.usage(usageDiff)
		return nil
	}
	if err != nil {
		return usageError(err)
	}
	if len(positional) == 0 {
		return usageError(errors.New("usage: inwx dns diff <file> [<zone>...]"))
	}
	saved, err := run.openSnapshot(positional[0])
	if err != nil {
		return usageError(err)
	}
	selected, err := normalizeZones(positional[1:])
	if err != nil {
		return usageError(err)
	}
	savedZones := saved.Zones
	if len(selected) > 0 {
		savedZones = make([]snapshot.Zone, 0, len(selected))
		for _, name := range selected {
			zone, ok := saved.Zone(name)
			if !ok {
				return usageError(fmt.Errorf("zone %s is not in the file", name))
			}
			savedZones = append(savedZones, zone)
		}
	}

	client, zones, failure := run.connectAndListZones(parent)
	if failure != nil {
		return failure
	}
	defer logout(client)

	result := struct {
		Identical bool       `json:"identical"`
		Zones     []zoneDiff `json:"zones"`
	}{Identical: true, Zones: make([]zoneDiff, 0, len(savedZones))}
	for _, zone := range savedZones {
		entry := zoneDiff{Zone: zone.Name, Status: zoneMissing}
		var current []dns.Record
		if _, err := pickZones(zones, []string{zone.Name}); err == nil {
			entry.Status = zoneDifferent
			current, err = run.readZone(parent, client, zone.Name)
			if err != nil {
				return classify(fmt.Errorf("zone %s: %w", zone.Name, err))
			}
		}
		entry.Difference = snapshot.Compare(zone.Records, current)
		if entry.Status == zoneDifferent && entry.Empty() {
			entry.Status = zoneIdentical
		} else {
			result.Identical = false
		}
		result.Zones = append(result.Zones, entry)
	}
	if !result.Identical {
		run.exit = 1
	}
	if run.global.json {
		return run.writeSuccess("dns.diff", result)
	}
	for _, zone := range result.Zones {
		_, _ = fmt.Fprintf(run.stdout, "%s %s\n", printable(zone.Zone), zone.Status)
		_, _ = fmt.Fprint(run.stdout, recordLines("  - missing  ", zone.Missing))
		_, _ = fmt.Fprint(run.stdout, recordLines("  + extra    ", zone.Extra))
		_, _ = fmt.Fprint(run.stdout, changedLines(zone.Changed))
	}
	return nil
}

type restoreOutput struct {
	Operation string             `json:"operation"`
	Zone      string             `json:"zone"`
	Create    []dns.Record       `json:"create"`
	Skipped   []mutation.Skipped `json:"skipped"`
	Changed   []snapshot.Changed `json:"changed"`
	Extra     []dns.Record       `json:"extra"`
	Expect    string             `json:"expect"`
	Applied   bool               `json:"applied"`
	Verified  bool               `json:"verified"`
	Recovered bool               `json:"recovered"`
	Created   []dns.Record       `json:"created"`
}

const (
	outcomeCreated    = "created"
	outcomeNotCreated = "not_created"
	outcomeUnknown    = "unknown"
)

type restoreOutcome struct {
	Outcome string     `json:"outcome"`
	Record  dns.Record `json:"record"`
}

func (run *invocation) restore(parent context.Context, args []string) *commandError {
	var expect string
	var apply bool
	flags := newFlagSet("restore")
	flags.StringVar(&expect, "expect", "", "")
	flags.BoolVar(&apply, "apply", false, "")
	positional, err := parseArgs(flags, args, 2)
	if errors.Is(err, flag.ErrHelp) {
		run.usage(usageRestore)
		return nil
	}
	if err == nil {
		err = validateExpect(apply, expect)
	}
	if err != nil {
		return usageError(err)
	}
	if len(positional) != 2 {
		return usageError(errors.New("usage: inwx dns restore <file> <zone>"))
	}
	saved, err := run.openSnapshot(positional[0])
	if err != nil {
		return usageError(err)
	}
	name, err := dns.NormalizeZone(positional[1])
	if err != nil {
		return usageError(err)
	}
	zone, ok := saved.Zone(name)
	if !ok {
		return usageError(fmt.Errorf("zone %s is not in the file", name))
	}

	ctx, cancel := run.deadline(parent)
	defer cancel()
	client, failure := run.connect(ctx)
	if failure != nil {
		return failure
	}
	defer logout(client)
	current, err := client.ListRecords(ctx, name)
	if err != nil {
		return classify(fmt.Errorf("zone %s: %w", name, err))
	}

	difference := snapshot.Compare(zone.Records, current)
	plan := mutation.Restore(run.target(), name, current, difference.Missing)
	output := restoreOutput{
		Operation: "restore",
		Zone:      name,
		Create:    plan.Create,
		Skipped:   plan.Skipped,
		Changed:   difference.Changed,
		Extra:     difference.Extra,
		Expect:    plan.Expect,
		Created:   []dns.Record{},
	}
	if !apply {
		return run.writeRestore(output)
	}
	if !mutation.ExpectMatches(expect, plan.Expect) {
		return conflictError(errors.New("state changed since preview; run a fresh preview"))
	}
	if len(plan.Create) == 0 {
		output.Verified = true
		return run.writeRestore(output)
	}

	ids, submitErr := run.createRecords(parent, client, plan.Create)
	records, readErr := run.reread(parent, client, name)
	outcomes := restoreOutcomes(plan.Create, ids, submitErr, records, readErr)
	for _, outcome := range outcomes {
		if outcome.Outcome == outcomeCreated {
			output.Created = append(output.Created, outcome.Record)
		}
	}
	interrupted := errors.Is(parent.Err(), context.Canceled)
	if len(output.Created) == len(plan.Create) && !interrupted {
		output.Applied = true
		output.Verified = true
		output.Recovered = submitErr != nil
		return run.writeRestore(output)
	}
	if submitErr == nil {
		submitErr = parent.Err()
	}
	return incompleteRestore(outcomes, submitErr, readErr)
}

// createRecords submits one record after the other and stops at the first
// error. It returns one ID for every request INWX confirmed.
func (run *invocation) createRecords(
	parent context.Context,
	client *inwx.Client,
	records []dns.Record,
) ([]string, error) {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		if err := parent.Err(); err != nil {
			return ids, errNotSent{err}
		}
		ctx, cancel := run.deadline(parent)
		id, err := client.CreateRecord(ctx, record)
		cancel()
		if err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// errNotSent marks an interruption between two requests.
type errNotSent struct{ error }

func (err errNotSent) Unwrap() error { return err.error }

func restoreOutcomes(
	requested []dns.Record,
	ids []string,
	submitErr error,
	records []dns.Record,
	readErr error,
) []restoreOutcome {
	outcomes := make([]restoreOutcome, len(requested))
	for index, record := range requested {
		outcome := restoreOutcome{Outcome: outcomeNotCreated, Record: record}
		submitted := index < len(ids)
		unclear := index == len(ids) && submitErr != nil &&
			!inwx.Rejected(submitErr) && !errors.As(submitErr, new(errNotSent))
		if submitted || unclear {
			outcome.Outcome = outcomeUnknown
			var final *dns.Record
			var ok bool
			if submitted {
				final, ok = mutation.VerifyCreate(records, ids[index], record)
			} else {
				final, ok = mutation.RecoverCreate(records, record)
			}
			if readErr == nil && ok {
				outcome = restoreOutcome{Outcome: outcomeCreated, Record: *final}
			}
		}
		outcomes[index] = outcome
	}
	return outcomes
}

func incompleteRestore(outcomes []restoreOutcome, submitErr, readErr error) *commandError {
	count := make(map[string]int)
	var lines strings.Builder
	for _, outcome := range outcomes {
		count[outcome.Outcome]++
		lines.WriteString(recordLines(fmt.Sprintf("  %-12s ", outcome.Outcome), []dns.Record{outcome.Record}))
	}
	cause := submitErr
	if cause == nil {
		cause = errors.New("INWX accepted the records, but the requested state was not observed")
	}
	if readErr != nil {
		cause = fmt.Errorf("%w; re-read failed: %w", cause, readErr)
	}
	result := classify(cause)
	if count[outcomeUnknown] > 0 {
		result.Code, result.Kind = 6, "verification"
	}
	result.AfterWrite = true
	result.Message = fmt.Sprintf("restore stopped: %d created, %d not created, %d unknown: %s",
		count[outcomeCreated], count[outcomeNotCreated], count[outcomeUnknown], cause)
	result.Details = struct {
		Records []restoreOutcome `json:"records"`
	}{outcomes}
	result.DetailText = lines.String()
	return result
}

func (run *invocation) writeRestore(output restoreOutput) *commandError {
	if run.global.json {
		return afterApply(run.writeSuccess("dns.restore", output), output.Applied)
	}
	_, _ = fmt.Fprintf(run.stdout, "Operation: restore\nZone: %s\n", output.Zone)
	if output.Applied {
		_, _ = fmt.Fprint(run.stdout, recordLines("  created  ", output.Created))
	} else {
		_, _ = fmt.Fprint(run.stdout, recordLines("  create   ", output.Create))
	}
	for _, skipped := range output.Skipped {
		_, _ = fmt.Fprint(run.stdout, recordLines("  skip     ", []dns.Record{skipped.Record}))
		_, _ = fmt.Fprintf(run.stdout, "           reason: %s\n", printable(skipped.Reason))
	}
	_, _ = fmt.Fprint(run.stdout, changedLines(output.Changed))
	_, _ = fmt.Fprint(run.stdout, recordLines("  extra    ", output.Extra))
	_, _ = fmt.Fprintf(run.stdout,
		"Restore creates missing records only. It leaves skipped, changed, and extra records alone.\n"+
			"Create: %d\nExpect: %s\nApplied: %t\nVerified: %t\n",
		len(output.Create), output.Expect, output.Applied, output.Verified)
	if run.stdout.err != nil {
		return afterApply(outputError(run.stdout.err), output.Applied)
	}
	return nil
}

func (run *invocation) openSnapshot(path string) (snapshot.Snapshot, error) {
	file, err := openRegularFile(path)
	if err != nil {
		return snapshot.Snapshot{}, fmt.Errorf("open export: %w", err)
	}
	defer file.Close()
	saved, err := snapshot.Read(file)
	if err != nil {
		return snapshot.Snapshot{}, fmt.Errorf("read export %s: %w", path, err)
	}
	if saved.Environment != run.environment.Name {
		return snapshot.Snapshot{}, fmt.Errorf(
			"the export comes from %s, but the selected environment is %s",
			saved.Environment, run.environment.Name)
	}
	return saved, nil
}

func (run *invocation) connectAndListZones(parent context.Context) (*inwx.Client, []inwx.Zone, *commandError) {
	ctx, cancel := run.deadline(parent)
	defer cancel()
	client, failure := run.connect(ctx)
	if failure != nil {
		return nil, nil, failure
	}
	zones, err := client.ListZones(ctx)
	if err != nil {
		logout(client)
		return nil, nil, classify(err)
	}
	return client, zones, nil
}

func (run *invocation) readZone(parent context.Context, client *inwx.Client, zone string) ([]dns.Record, error) {
	ctx, cancel := run.deadline(parent)
	defer cancel()
	return client.ListRecords(ctx, zone)
}

func normalizeZones(names []string) ([]string, error) {
	zones := make([]string, 0, len(names))
	seen := make(map[string]bool)
	for _, name := range names {
		zone, err := dns.NormalizeZone(name)
		if err != nil {
			return nil, err
		}
		if !seen[zone] {
			seen[zone] = true
			zones = append(zones, zone)
		}
	}
	return zones, nil
}

func pickZones(zones []inwx.Zone, names []string) ([]inwx.Zone, error) {
	picked := make([]inwx.Zone, 0, len(names))
	for _, name := range names {
		found := false
		for _, zone := range zones {
			if zone.Name == name {
				picked, found = append(picked, zone), true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("zone %s is not in this account", name)
		}
	}
	return picked, nil
}

func recordLines(prefix string, records []dns.Record) string {
	var lines strings.Builder
	for _, record := range records {
		_, _ = fmt.Fprintf(&lines, "%s%s\n", prefix, recordLine(record))
	}
	return lines.String()
}

func changedLines(changed []snapshot.Changed) string {
	var lines strings.Builder
	for _, change := range changed {
		_, _ = fmt.Fprintf(&lines, "  ~ saved    %s\n  ~ current  %s\n",
			recordLine(change.Saved), recordLine(change.Current))
	}
	return lines.String()
}

func recordLine(record dns.Record) string {
	line := fmt.Sprintf("%s %s %d ", record.Name, record.Type, record.TTL)
	if record.Priority != nil {
		line += fmt.Sprintf("%d ", *record.Priority)
	}
	line += record.Value
	if record.Redirect != nil {
		line += " " + plainJSON(record.Redirect)
	}
	return printable(line)
}
