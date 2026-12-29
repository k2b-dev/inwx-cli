package dns

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// Changes lists the fields an update replaces. Fields that are not set keep
// the state INWX reported, even when that state would not be accepted as
// input today.
type Changes struct {
	Name     *string
	Value    *string
	TTL      *int
	Priority *uint16
}

// Validate reports every problem that does not depend on the current record,
// so that a command can fail before it contacts INWX.
func (changes Changes) Validate(zone string) error {
	if changes.Name != nil {
		if _, _, err := NormalizeInputName(*changes.Name, zone); err != nil {
			return err
		}
	}
	if changes.Value != nil && !utf8.ValidString(*changes.Value) {
		return errors.New("invalid record value: value is not valid UTF-8 text")
	}
	if changes.TTL != nil {
		return validateTTL(*changes.TTL)
	}
	return nil
}

// Apply returns record with the changed fields replaced.
func (changes Changes) Apply(record Record) (Record, error) {
	if err := changes.Validate(record.Zone); err != nil {
		return Record{}, err
	}
	if changes.Name != nil {
		name, fqdn, err := NormalizeInputName(*changes.Name, record.Zone)
		if err != nil {
			return Record{}, err
		}
		record.Name, record.FQDN = name, fqdn
	}
	if changes.Value != nil {
		value, err := inputValue(record.Type, *changes.Value)
		if err != nil {
			return Record{}, fmt.Errorf("invalid %s record value: %w", record.Type, err)
		}
		record.Value = value
	}
	if changes.TTL != nil {
		record.TTL = *changes.TTL
	}
	if changes.Priority != nil {
		if record.Type != "MX" {
			return Record{}, errPriorityType
		}
		record.Priority = changes.Priority
	}
	return record, nil
}
