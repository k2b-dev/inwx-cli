package mutation

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/k2b-dev/inwx-cli/internal/dns"
)

const schemaVersion = "inwx.cli/v1"

// Target names what a token is bound to. The account never appears in
// output; it only keeps a preview from being applied to another account.
type Target struct {
	Environment string
	Account     string
}

type Plan struct {
	Operation string      `json:"operation"`
	Zone      string      `json:"zone"`
	Before    *dns.Record `json:"before"`
	After     *dns.Record `json:"after"`
	Expect    string      `json:"expect"`
	Noop      bool        `json:"noop"`
}

type ConflictError struct {
	Message string
}

func (err *ConflictError) Error() string { return err.Message }

func Create(target Target, records []dns.Record, requested dns.Record) (Plan, error) {
	if requested.ID != "" {
		return Plan{}, errors.New("new record must not have an ID")
	}
	relevant := ownerRecords(records, requested.Name, "")
	if err := ownerConflict(relevant, requested); err != nil {
		return Plan{}, err
	}
	plan := Plan{Operation: "create", Zone: requested.Zone, After: recordPointer(requested)}
	plan.Expect = token(target, plan, relevant)
	return plan, nil
}

func Update(
	target Target,
	records []dns.Record,
	id string,
	changes dns.Changes,
) (Plan, error) {
	current, err := exactRecord(records, id)
	if err != nil {
		return Plan{}, err
	}
	if !dns.IsMutableType(current.Type) {
		return Plan{}, protectedType(current.Type)
	}
	requested, err := changes.Apply(current)
	if err != nil {
		return Plan{}, err
	}
	if requested.Name != current.Name || requested.Value != current.Value {
		if err := ownerConflict(ownerRecords(records, requested.Name, current.ID), requested); err != nil {
			return Plan{}, err
		}
	}
	plan := Plan{
		Operation: "update",
		Zone:      current.Zone,
		Before:    recordPointer(current),
		After:     recordPointer(requested),
		Noop:      sameRecordState(current, requested, true),
	}
	plan.Expect = token(target, plan, []dns.Record{current})
	return plan, nil
}

func Delete(target Target, records []dns.Record, zone string, id string) (Plan, error) {
	current, err := exactRecord(records, id)
	if err != nil {
		return Plan{}, err
	}
	if current.Zone != zone {
		return Plan{}, &ConflictError{Message: "record ID is outside the selected zone"}
	}
	if !dns.IsMutableType(current.Type) {
		return Plan{}, protectedType(current.Type)
	}
	plan := Plan{
		Operation: "delete",
		Zone:      zone,
		Before:    recordPointer(current),
	}
	plan.Expect = token(target, plan, []dns.Record{current})
	return plan, nil
}

func ExpectMatches(expected, actual string) bool {
	if len(expected) != len(actual) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) == 1
}

func VerifyCreate(records []dns.Record, id string, requested dns.Record) (*dns.Record, bool) {
	current, err := exactRecord(records, id)
	if err != nil || !sameRecordState(current, requested, false) {
		return nil, false
	}
	return recordPointer(current), true
}

func RecoverCreate(records []dns.Record, requested dns.Record) (*dns.Record, bool) {
	matches := make([]dns.Record, 0, 1)
	for _, current := range records {
		if sameRecordState(current, requested, false) {
			matches = append(matches, current)
		}
	}
	if len(matches) != 1 {
		return nil, false
	}
	return recordPointer(matches[0]), true
}

func VerifyUpdate(records []dns.Record, requested dns.Record) (*dns.Record, bool) {
	current, err := exactRecord(records, requested.ID)
	if err != nil || !sameRecordState(current, requested, true) {
		return nil, false
	}
	return recordPointer(current), true
}

func VerifyDelete(records []dns.Record, id string) bool {
	_, err := exactRecord(records, id)
	var conflict *ConflictError
	return errors.As(err, &conflict) && conflict.Message == "record ID does not exist"
}

func protectedType(recordType string) error {
	return &ConflictError{Message: fmt.Sprintf(
		"record type %s is protected; only A, AAAA, CNAME, TXT, and MX can be changed", recordType,
	)}
}

// ownerConflict applies the rules INWX enforces for one name, plus CNAME
// exclusivity, which INWX does not enforce. INWX allows a name, type, and
// value only once, whatever the TTL or priority, and ignores case.
func ownerConflict(owner []dns.Record, requested dns.Record) error {
	for _, current := range owner {
		if current.Type == requested.Type && strings.EqualFold(current.Value, requested.Value) {
			message := "another record already has this name, type, and value"
			if current.ID != "" {
				message += ": ID " + current.ID
			}
			return &ConflictError{Message: message}
		}
		if current.Type == "CNAME" || requested.Type == "CNAME" {
			return &ConflictError{Message: "CNAME records cannot coexist with another record at the same name"}
		}
	}
	return nil
}

func ownerRecords(records []dns.Record, name, excludeID string) []dns.Record {
	relevant := make([]dns.Record, 0)
	for _, record := range records {
		excluded := excludeID != "" && record.ID == excludeID
		if record.Name == name && !excluded {
			relevant = append(relevant, record)
		}
	}
	dns.SortRecords(relevant)
	return relevant
}

func exactRecord(records []dns.Record, id string) (dns.Record, error) {
	if id == "" {
		return dns.Record{}, errors.New("record ID is required")
	}
	matches := make([]dns.Record, 0, 1)
	for _, record := range records {
		if record.ID == id {
			matches = append(matches, record)
		}
	}
	switch len(matches) {
	case 0:
		return dns.Record{}, &ConflictError{Message: "record ID does not exist"}
	case 1:
		return matches[0], nil
	default:
		return dns.Record{}, &ConflictError{Message: "record ID is ambiguous"}
	}
}

func sameRecordState(left, right dns.Record, includeID bool) bool {
	if includeID && left.ID != right.ID {
		return false
	}
	return left.Zone == right.Zone &&
		left.Name == right.Name &&
		left.FQDN == right.FQDN &&
		left.Type == right.Type &&
		left.Value == right.Value &&
		left.TTL == right.TTL &&
		equalPriority(left.Priority, right.Priority)
}

func equalPriority(left, right *uint16) bool {
	return left == nil && right == nil ||
		left != nil && right != nil && *left == *right
}

func token(target Target, plan Plan, relevant []dns.Record) string {
	return tokenOver(target, plan.Zone, plan.Operation, relevant, plan.After)
}

func tokenOver(target Target, zone, operation string, relevant []dns.Record, requested any) string {
	relevant = append([]dns.Record(nil), relevant...)
	dns.SortRecords(relevant)
	currentJSON, _ := json.Marshal(relevant)
	requestedJSON, _ := json.Marshal(requested)
	sum := sha256.Sum256([]byte(strings.Join([]string{
		schemaVersion, target.Environment, target.Account, zone, operation,
		string(currentJSON), string(requestedJSON),
	}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func recordPointer(record dns.Record) *dns.Record {
	copy := record
	return &copy
}
