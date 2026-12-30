package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/k2b-dev/inwx-cli/internal/config"
	"github.com/k2b-dev/inwx-cli/internal/dns"
	"github.com/k2b-dev/inwx-cli/internal/inwx"
)

const schemaVersion = "inwx.cli/v1"

type Options struct {
	Version          string
	Commit           string
	Date             string
	LookupEnv        config.LookupEnv
	HTTPClient       *http.Client
	EndpointOverride string
	Now              func() time.Time
	Sleep            func(context.Context, time.Duration) error
	Stdin            io.Reader
}

type globalOptions struct {
	json        bool
	environment string
	timeout     time.Duration
	retries     int
}

type commandError struct {
	Code       int
	Kind       string
	Message    string
	APICode    int
	ReasonCode string
	// Details is optional structured data for JSON. DetailText is the same
	// information for people.
	Details    any
	DetailText string
	// AfterWrite marks errors that describe the state after a write. They
	// stay visible when the command was interrupted.
	AfterWrite bool
}

func (err *commandError) Error() string {
	return err.Message
}

// invocation is the state of one command run.
type invocation struct {
	stdout      *outputWriter
	global      globalOptions
	environment config.Environment
	options     Options
	credentials config.Credentials
	// exit is the code of a command that finished without an error.
	exit int
}

func Run(
	parent context.Context,
	args []string,
	stdout io.Writer,
	stderr io.Writer,
	options Options,
) int {
	if options.LookupEnv == nil {
		options.LookupEnv = os.LookupEnv
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	run := &invocation{stdout: &outputWriter{writer: stdout}, options: options}

	global, rest, err := parseGlobal(args)
	run.global = global
	run.environment.Name = environmentLabel(global, options)
	if err != nil {
		return run.writeFailure(stderr, commandName(rest), usageError(err))
	}
	environment, err := config.ResolveEnvironment(global.environment, options.LookupEnv)
	if err != nil {
		return run.writeFailure(stderr, commandName(rest), configError(err))
	}
	if options.EndpointOverride != "" {
		environment.Endpoint = options.EndpointOverride
	}
	run.environment = environment

	if len(rest) == 0 {
		rest = []string{"help"}
	}
	runErr := run.dispatch(parent, rest)
	if runErr == nil && run.stdout.err != nil {
		runErr = outputError(run.stdout.err)
	}
	if runErr == nil {
		return run.exit
	}
	if errors.Is(parent.Err(), context.Canceled) {
		message := "interrupted"
		if runErr.AfterWrite {
			message += "; " + runErr.Message
		}
		runErr.Code, runErr.Kind, runErr.Message = 130, "interrupted", message
	} else if runErr.Kind == "usage" {
		runErr.Message += misplacedGlobalFlag(rest)
	}
	return run.writeFailure(stderr, commandName(rest), runErr)
}

func (run *invocation) dispatch(parent context.Context, args []string) *commandError {
	switch args[0] {
	case "help":
		if len(args) != 1 {
			return usageError(errors.New("help accepts no arguments"))
		}
		writeRootHelp(run.stdout)
		return nil
	case "version":
		return run.version(args[1:])
	case "auth":
		return run.auth(parent, args[1:])
	case "dns":
		return run.dns(parent, args[1:])
	default:
		return usageError(fmt.Errorf("unknown command %q", args[0]))
	}
}

// deadline limits one step. Commands with a single step use it once. Commands
// that work through a list use it for every zone or record.
func (run *invocation) deadline(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, run.global.timeout)
}

func misplacedGlobalFlag(args []string) string {
	for _, arg := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		switch name {
		case "json", "environment", "timeout", "retries":
			return fmt.Sprintf("; --%s is a global flag and belongs before the command: inwx --%s ... %s",
				name, name, args[0])
		}
	}
	return ""
}

func parseGlobal(args []string) (globalOptions, []string, error) {
	options := globalOptions{
		timeout: 20 * time.Second,
		retries: 2,
	}
	flags := flag.NewFlagSet("inwx", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&options.json, "json", false, "")
	flags.StringVar(&options.environment, "environment", "", "")
	flags.DurationVar(&options.timeout, "timeout", options.timeout, "")
	flags.IntVar(&options.retries, "retries", options.retries, "")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return options, []string{"help"}, nil
		}
		return options, nil, err
	}
	if options.timeout < time.Second || options.timeout > 5*time.Minute {
		return options, flags.Args(), errors.New("--timeout must be between 1s and 5m")
	}
	if options.retries < 0 || options.retries > 5 {
		return options, flags.Args(), errors.New("--retries must be between 0 and 5")
	}
	return options, flags.Args(), nil
}

func (run *invocation) version(args []string) *commandError {
	if len(args) == 1 && isHelp(args[0]) {
		run.usage(usageVersion)
		return nil
	}
	if len(args) != 0 {
		return usageError(errors.New("version accepts no arguments"))
	}
	data := struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
		Date    string `json:"date"`
	}{
		Version: run.options.Version,
		Commit:  run.options.Commit,
		Date:    run.options.Date,
	}
	if run.global.json {
		return run.writeSuccess("version", data)
	}
	_, _ = fmt.Fprintf(run.stdout, "inwx %s (commit %s, built %s)\n", data.Version, data.Commit, data.Date)
	return nil
}

func (run *invocation) auth(parent context.Context, args []string) *commandError {
	if len(args) == 1 && isHelp(args[0]) ||
		len(args) == 2 && args[0] == "check" && isHelp(args[1]) {
		run.usage(usageAuthCheck)
		return nil
	}
	if len(args) != 1 || args[0] != "check" {
		return usageError(errors.New("usage: inwx auth check"))
	}

	ctx, cancel := run.deadline(parent)
	defer cancel()
	client, failure := run.connect(ctx)
	if failure != nil {
		return failure
	}
	defer logout(client)

	data := struct {
		Authenticated bool `json:"authenticated"`
	}{Authenticated: true}
	if run.global.json {
		return run.writeSuccess("auth.check", data)
	}
	_, _ = fmt.Fprintf(run.stdout, "Authentication successful (%s)\n", run.environment.Name)
	return nil
}

func (run *invocation) dns(parent context.Context, args []string) *commandError {
	if len(args) == 1 && isHelp(args[0]) {
		run.usage(usageZonesList, usageRecordsList, usageCreate, usageUpdate, usageDelete,
			usageExport, usageDiff, usageRestore)
		return nil
	}
	if len(args) == 0 {
		return usageError(errors.New("usage: inwx dns zones|records|export|diff|restore"))
	}
	switch args[0] {
	case "zones":
		return run.zones(parent, args[1:])
	case "records":
		return run.records(parent, args[1:])
	case "export":
		return run.export(parent, args[1:])
	case "diff":
		return run.diff(parent, args[1:])
	case "restore":
		return run.restore(parent, args[1:])
	default:
		return usageError(fmt.Errorf("unknown dns command %q", args[0]))
	}
}

func (run *invocation) zones(parent context.Context, args []string) *commandError {
	if len(args) == 1 && isHelp(args[0]) ||
		len(args) == 2 && args[0] == "list" && isHelp(args[1]) {
		run.usage(usageZonesList)
		return nil
	}
	if len(args) != 1 || args[0] != "list" {
		return usageError(errors.New("usage: inwx dns zones list"))
	}

	ctx, cancel := run.deadline(parent)
	defer cancel()
	client, failure := run.connect(ctx)
	if failure != nil {
		return failure
	}
	defer logout(client)

	zones, err := client.ListZones(ctx)
	if err != nil {
		return classify(err)
	}
	data := struct {
		Zones []inwx.Zone `json:"zones"`
	}{Zones: zones}
	if run.global.json {
		return run.writeSuccess("dns.zones.list", data)
	}
	if len(zones) == 0 {
		_, _ = fmt.Fprintln(run.stdout, "No zones found.")
		return nil
	}
	table := tabwriter.NewWriter(run.stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "ZONE\tTYPE")
	for _, zone := range zones {
		_, _ = fmt.Fprintf(table, "%s\t%s\n", printable(zone.Name), printable(zone.Type))
	}
	_ = table.Flush()
	return nil
}

func (run *invocation) records(parent context.Context, args []string) *commandError {
	if len(args) == 1 && isHelp(args[0]) {
		run.usage(usageRecordsList, usageCreate, usageUpdate, usageDelete)
		return nil
	}
	if len(args) == 0 {
		return usageError(errors.New("usage: inwx dns records list|create|update|delete"))
	}
	switch args[0] {
	case "list":
		return run.listRecords(parent, args[1:])
	case "create", "update", "delete":
		return run.mutateRecord(parent, args[0], args[1:])
	default:
		return usageError(errors.New("usage: inwx dns records list|create|update|delete"))
	}
}

func (run *invocation) listRecords(parent context.Context, args []string) *commandError {
	var typeFilter, nameFilter string
	flags := newFlagSet("records list")
	flags.StringVar(&typeFilter, "type", "", "")
	flags.StringVar(&nameFilter, "name", "", "")
	positional, err := parseArgs(flags, args, 1)
	if errors.Is(err, flag.ErrHelp) {
		run.usage(usageRecordsList)
		return nil
	}
	if err != nil {
		return usageError(err)
	}
	if len(positional) != 1 {
		return usageError(errors.New("usage: inwx dns records list <zone> [--type TYPE] [--name NAME]"))
	}
	zone, err := dns.NormalizeZone(positional[0])
	if err != nil {
		return usageError(err)
	}
	typeFilter = strings.ToUpper(typeFilter)
	if strings.ContainsFunc(typeFilter, func(character rune) bool {
		return (character < 'A' || character > 'Z') && (character < '0' || character > '9')
	}) {
		return usageError(errors.New("--type must be a record type such as A, MX, or CAA"))
	}
	canonicalName := ""
	if nameFilter != "" {
		canonicalName, _, err = dns.NormalizeInputName(nameFilter, zone)
		if err != nil {
			return usageError(err)
		}
	}

	ctx, cancel := run.deadline(parent)
	defer cancel()
	client, failure := run.connect(ctx)
	if failure != nil {
		return failure
	}
	defer logout(client)

	records, err := client.ListRecords(ctx, zone)
	if err != nil {
		return classify(err)
	}
	filtered := records[:0]
	for _, record := range records {
		if typeFilter != "" && record.Type != typeFilter {
			continue
		}
		if canonicalName != "" && record.Name != canonicalName {
			continue
		}
		filtered = append(filtered, record)
	}

	data := struct {
		Zone    string       `json:"zone"`
		Records []dns.Record `json:"records"`
	}{Zone: zone, Records: filtered}
	if run.global.json {
		return run.writeSuccess("dns.records.list", data)
	}
	if len(filtered) == 0 {
		_, _ = fmt.Fprintf(run.stdout, "No records found in %s.\n", zone)
		return nil
	}
	table := tabwriter.NewWriter(run.stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "ID\tNAME\tTYPE\tVALUE\tTTL\tPRIORITY")
	for _, record := range filtered {
		priority := "-"
		if record.Priority != nil {
			priority = strconv.Itoa(int(*record.Priority))
		}
		_, _ = fmt.Fprintf(
			table,
			"%s\t%s\t%s\t%s\t%d\t%s\n",
			printable(record.ID),
			printable(record.Name),
			printable(record.Type),
			printable(record.Value),
			record.TTL,
			priority,
		)
	}
	_ = table.Flush()
	return nil
}

func (run *invocation) connect(ctx context.Context) (*inwx.Client, *commandError) {
	credentials, err := config.LoadCredentials(run.options.LookupEnv)
	if err != nil {
		return nil, configError(err)
	}
	run.credentials = credentials
	client, err := inwx.New(inwx.Options{
		Endpoint:     run.environment.Endpoint,
		Username:     credentials.Username,
		Password:     credentials.Password,
		SharedSecret: credentials.SharedSecret,
		Retries:      run.global.retries,
		HTTPClient:   run.options.HTTPClient,
		Now:          run.options.Now,
		Sleep:        run.options.Sleep,
	})
	if err != nil {
		return nil, classify(err)
	}
	if err := client.Login(ctx); err != nil {
		return nil, classify(err)
	}
	return client, nil
}

func logout(client *inwx.Client) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = client.Logout(ctx)
}

func newFlagSet(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

// parseArgs reads up to limit leading positional arguments and then flags. It
// returns flag.ErrHelp for --help in any position where a flag is allowed.
func parseArgs(flags *flag.FlagSet, args []string, limit int) ([]string, error) {
	count := 0
	for count < len(args) && count < limit && !strings.HasPrefix(args[count], "-") {
		count++
	}
	if err := flags.Parse(args[count:]); err != nil {
		return nil, err
	}
	if flags.NArg() != 0 {
		return nil, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	return args[:count], nil
}

func isHelp(value string) bool {
	return value == "--help" || value == "-h"
}

func environmentLabel(global globalOptions, options Options) string {
	if global.environment != "" {
		return global.environment
	}
	if value, ok := options.LookupEnv("INWX_ENVIRONMENT"); ok && value != "" {
		return value
	}
	return "production"
}

func writeRootHelp(writer io.Writer) {
	_, _ = io.WriteString(writer, `inwx - unofficial community CLI for INWX DNS

Usage:
  inwx [global flags] version
  inwx [global flags] auth check
  inwx [global flags] dns zones list
  inwx [global flags] dns records list <zone> [--type TYPE] [--name NAME]
  inwx [global flags] dns records create <zone> --type TYPE --name NAME (--value VALUE | --value-file PATH | --value-stdin)
  inwx [global flags] dns records update <zone> --id ID [changed fields]
  inwx [global flags] dns records delete <zone> --id ID
  inwx [global flags] dns export (<zone>... | --all)
  inwx [global flags] dns diff <file> [<zone>...]
  inwx [global flags] dns restore <file> <zone>

Global flags:
  --json                         emit versioned JSON
  --environment production|ote  select the fixed INWX endpoint
  --timeout 20s                  deadline (1s..5m), per zone or record for
                                 export, diff, and restore
  --retries 2                    read retry count (0..5)

This is an unofficial community project. It is not affiliated with, endorsed
by, maintained by, or supported by INWX GmbH. Official services and support:
https://www.inwx.com/
`)
}
