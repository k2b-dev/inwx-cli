package dns

import (
	"errors"
	"fmt"
	"strings"
)

// Recreate turns a record read earlier into a create request. It accepts
// every target INWX itself stores, such as mail servers with an underscore,
// and refuses values that INWX would not store unchanged.
func Recreate(saved Record) (Record, error) {
	if !IsMutableType(saved.Type) {
		return Record{}, fmt.Errorf("record type %s cannot be created", saved.Type)
	}
	name, fqdn, err := NormalizeInputName(saved.FQDN, saved.Zone)
	if err != nil {
		return Record{}, err
	}
	if name != saved.Name || fqdn != saved.FQDN {
		return Record{}, errors.New("record name is not in canonical form")
	}
	if err := validateTTL(saved.TTL); err != nil {
		return Record{}, err
	}
	if (saved.Type == "MX") != (saved.Priority != nil) {
		return Record{}, errors.New("priority is required for MX records and only valid there")
	}

	switch {
	case saved.Type == "MX" && saved.Value == ".":
	case saved.Type == "CNAME" || saved.Type == "MX":
		target, ok := strings.CutSuffix(saved.Value, ".")
		if !ok {
			return Record{}, fmt.Errorf("invalid %s record value: target must end with a dot", saved.Type)
		}
		if err := validateDomain(target, true); err != nil {
			return Record{}, fmt.Errorf("invalid %s record value: %w", saved.Type, err)
		}
	default:
		value, err := inputValue(saved.Type, saved.Value)
		if err != nil {
			return Record{}, fmt.Errorf("invalid %s record value: %w", saved.Type, err)
		}
		if value != saved.Value {
			return Record{}, errors.New("record value is not in canonical form")
		}
	}

	saved.ID = ""
	return saved, nil
}
