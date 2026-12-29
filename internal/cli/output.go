package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/k2b-dev/inwx-cli/internal/inwx"
)

const (
	usageVersion     = "version"
	usageAuthCheck   = "auth check"
	usageZonesList   = "dns zones list"
	usageRecordsList = "dns records list <zone> [--type TYPE] [--name NAME]"
	usageCreate      = "dns records create <zone> --type TYPE --name NAME (--value VALUE | --value-file PATH | --value-stdin) [--ttl SECONDS] [--priority NUMBER] [--expect TOKEN --apply]"
	usageUpdate      = "dns records update <zone> --id ID [--name NAME] [--value VALUE | --value-file PATH | --value-stdin] [--ttl SECONDS] [--priority NUMBER] [--expect TOKEN --apply]"
	usageDelete      = "dns records delete <zone> --id ID [--expect TOKEN --apply]"
	usageExport      = "dns export (<zone>... | --all)"
	usageDiff        = "dns diff <file> [<zone>...]"
	usageRestore     = "dns restore <file> <zone> [--expect TOKEN --apply]"
)

func (run *invocation) usage(commands ...string) {
	if len(commands) == 1 {
		_, _ = fmt.Fprintf(run.stdout, "Usage: inwx [global flags] %s\n", commands[0])
		return
	}
	_, _ = fmt.Fprintln(run.stdout, "Usage:")
	for _, command := range commands {
		_, _ = fmt.Fprintf(run.stdout, "  inwx [global flags] %s\n", command)
	}
}

// outputWriter remembers the first write error, so that a command whose
// output was lost never exits with success.
type outputWriter struct {
	writer io.Writer
	err    error
}

func (output *outputWriter) Write(content []byte) (int, error) {
	if output.err != nil {
		return 0, output.err
	}
	written, err := output.writer.Write(content)
	output.err = err
	return written, err
}

type successEnvelope struct {
	SchemaVersion string `json:"schema_version"`
	Command       string `json:"command"`
	Environment   string `json:"environment"`
	OK            bool   `json:"ok"`
	Data          any    `json:"data"`
}

func (run *invocation) writeSuccess(command string, data any) *commandError {
	if err := json.NewEncoder(run.stdout).Encode(run.envelope(command, data)); err != nil {
		return outputError(err)
	}
	return nil
}

func (run *invocation) envelope(command string, data any) successEnvelope {
	return successEnvelope{
		SchemaVersion: schemaVersion,
		Command:       command,
		Environment:   run.environment.Name,
		OK:            true,
		Data:          data,
	}
}

// writeFailure is the only way an error leaves the program. Redaction happens
// here so that no error path can forget it.
func (run *invocation) writeFailure(writer io.Writer, command string, err *commandError) int {
	message := run.redact(err.Message)
	if !run.global.json {
		_, _ = fmt.Fprintf(writer, "inwx: %s\n%s", message, err.DetailText)
		return err.Code
	}
	errorData := struct {
		Kind       string `json:"kind"`
		Message    string `json:"message"`
		APICode    int    `json:"api_code,omitempty"`
		ReasonCode string `json:"reason_code,omitempty"`
		Details    any    `json:"details,omitempty"`
	}{
		Kind:       err.Kind,
		Message:    message,
		APICode:    err.APICode,
		ReasonCode: run.redact(err.ReasonCode),
		Details:    err.Details,
	}
	envelope := struct {
		SchemaVersion string `json:"schema_version"`
		Command       string `json:"command"`
		Environment   string `json:"environment"`
		OK            bool   `json:"ok"`
		Error         any    `json:"error"`
	}{
		SchemaVersion: schemaVersion,
		Command:       command,
		Environment:   run.environment.Name,
		OK:            false,
		Error:         errorData,
	}
	_ = json.NewEncoder(writer).Encode(envelope)
	return err.Code
}

func (run *invocation) redact(message string) string {
	return redact(message,
		run.credentials.Username, run.credentials.Password, run.credentials.SharedSecret)
}

// redact replaces the longest secret first. Otherwise a short secret inside a
// longer one would leave the rest of the longer one readable.
func redact(message string, secrets ...string) string {
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[REDACTED]")
		}
	}
	return message
}

func classify(err error) *commandError {
	result := &commandError{Code: 4, Kind: "api", Message: err.Error()}
	var auth *inwx.AuthError
	if errors.As(err, &auth) {
		result.Code, result.Kind = 3, "authentication"
	}
	var api *inwx.APIError
	if errors.As(err, &api) {
		result.APICode, result.ReasonCode = api.Code, api.ReasonCode
	}
	return result
}

func usageError(err error) *commandError {
	return &commandError{Code: 2, Kind: "usage", Message: err.Error()}
}

func configError(err error) *commandError {
	return &commandError{Code: 3, Kind: "configuration", Message: err.Error()}
}

func outputError(err error) *commandError {
	return &commandError{Code: 4, Kind: "output", Message: "write output: " + err.Error()}
}

func conflictError(err error) *commandError {
	return &commandError{Code: 5, Kind: "conflict", Message: err.Error()}
}

func verificationError(err error) *commandError {
	return &commandError{Code: 6, Kind: "verification", Message: err.Error(), AfterWrite: true}
}

var commandNames = []string{
	"help", "version", "auth check", "auth",
	"dns zones list", "dns zones",
	"dns records list", "dns records create", "dns records update", "dns records delete", "dns records",
	"dns export", "dns diff", "dns restore", "dns",
}

// commandName never includes user input such as a zone or file name.
func commandName(args []string) string {
	line := strings.Join(args, " ") + " "
	for _, name := range commandNames {
		if strings.HasPrefix(line, name+" ") {
			return strings.ReplaceAll(name, " ", ".")
		}
	}
	return ""
}

// printable escapes control characters, because record values are untrusted
// and could otherwise break the table or control the terminal.
func printable(value string) string {
	if !strings.ContainsFunc(value, unicode.IsControl) {
		return value
	}
	var result strings.Builder
	for _, character := range value {
		if unicode.IsControl(character) {
			quoted := strconv.QuoteRune(character)
			result.WriteString(quoted[1 : len(quoted)-1])
			continue
		}
		result.WriteRune(character)
	}
	return result.String()
}

// plainJSON is compact JSON for people, without HTML escaping.
func plainJSON(value any) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	return strings.TrimSuffix(buffer.String(), "\n")
}
