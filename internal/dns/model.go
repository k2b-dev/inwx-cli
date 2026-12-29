package dns

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// INWX rejects TTL values outside this range.
const (
	MinTTL = 300
	MaxTTL = 2764800
)

type StringID string

func (id *StringID) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		return errors.New("record ID is null")
	}

	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		if text == "" {
			return errors.New("record ID is empty")
		}
		*id = StringID(text)
		return nil
	}

	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return errors.New("record ID must be a string or integer")
	}
	if _, err := strconv.ParseUint(number.String(), 10, 64); err != nil {
		return errors.New("record ID must be a non-negative integer")
	}
	*id = StringID(number.String())
	return nil
}

type RawRecord struct {
	ID       StringID `json:"id"`
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Content  string   `json:"content"`
	TTL      int      `json:"ttl"`
	Priority uint64   `json:"prio"`

	RedirectType        string `json:"urlRedirectType"`
	RedirectAppend      bool   `json:"urlAppend"`
	RedirectTitle       string `json:"urlRedirectTitle"`
	RedirectDescription string `json:"urlRedirectDescription"`
	RedirectKeywords    string `json:"urlRedirectKeywords"`
	RedirectFavIcon     string `json:"urlRedirectFavIcon"`
}

type Record struct {
	ID       string    `json:"id"`
	Zone     string    `json:"zone"`
	Name     string    `json:"name"`
	FQDN     string    `json:"fqdn"`
	Type     string    `json:"type"`
	Value    string    `json:"value"`
	TTL      int       `json:"ttl"`
	Priority *uint16   `json:"priority,omitempty"`
	Redirect *Redirect `json:"redirect,omitempty"`
}

// Redirect holds the settings INWX keeps next to the value of a URL record.
type Redirect struct {
	Type        string `json:"type"`
	Append      bool   `json:"append"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Keywords    string `json:"keywords,omitempty"`
	FavIcon     string `json:"fav_icon,omitempty"`
}

func NormalizeZone(input string) (string, error) {
	if input == "" || input != strings.TrimSpace(input) {
		return "", errors.New("zone must be a non-empty name without surrounding whitespace")
	}
	if strings.HasSuffix(input, "..") {
		return "", errors.New("zone must contain at most one trailing dot")
	}

	ascii, err := idna.Lookup.ToASCII(strings.TrimSuffix(input, "."))
	if err != nil {
		return "", fmt.Errorf("invalid zone: %w", err)
	}
	ascii = strings.ToLower(ascii)
	if err := validateDomain(ascii, false); err != nil {
		return "", fmt.Errorf("invalid zone: %w", err)
	}
	return ascii + ".", nil
}

func NormalizeInputName(input, zone string) (string, string, error) {
	if input == "@" {
		return "@", zone, nil
	}
	if input == "" || input != strings.TrimSpace(input) {
		return "", "", errors.New("record name must be non-empty without surrounding whitespace")
	}
	if strings.HasSuffix(input, "..") {
		return "", "", errors.New("record name must contain at most one trailing dot")
	}

	absoluteInput := strings.HasSuffix(input, ".")
	ascii, err := ownerName(strings.TrimSuffix(input, "."))
	if err != nil {
		return "", "", fmt.Errorf("invalid record name: %w", err)
	}

	zoneName := strings.TrimSuffix(zone, ".")
	if ascii == zoneName {
		return "@", zone, nil
	}
	if strings.HasSuffix(ascii, "."+zoneName) {
		relative := strings.TrimSuffix(ascii, "."+zoneName)
		return relative, ascii + ".", nil
	}
	if absoluteInput {
		return "", "", errors.New("record name is outside the selected zone")
	}

	fqdn := ascii + "." + zoneName
	if len(fqdn) > maxNameLength {
		return "", "", errors.New("invalid record name: domain length must be 1..253 bytes")
	}
	return ascii, fqdn + ".", nil
}

// ZoneFromAPI keeps a zone readable even when its name would not be accepted
// as input.
func ZoneFromAPI(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." {
		return "", errors.New("zone name is empty")
	}
	return lenientName(strings.TrimSuffix(name, ".")) + ".", nil
}

// FromAPI normalizes what it understands and keeps everything else as INWX
// delivered it. One unusual record must never hide the rest of a zone. Input
// rules belong to NewRecord and Changes.
func FromAPI(zone string, raw RawRecord) (Record, error) {
	if raw.ID == "" {
		return Record{}, errors.New("record ID is empty")
	}
	recordType := strings.ToUpper(raw.Type)
	if recordType == "" {
		return Record{}, errors.New("record type is empty")
	}
	if raw.Priority > 65535 {
		return Record{}, fmt.Errorf("record priority %d exceeds 65535", raw.Priority)
	}

	zoneName := strings.TrimSuffix(zone, ".")
	fullName := lenientName(strings.TrimSuffix(raw.Name, "."))
	name, inZone := strings.CutSuffix(fullName, "."+zoneName)
	if fullName == zoneName {
		name, inZone = "@", true
	}
	if !inZone || name == "" {
		return Record{}, errors.New("record name is outside the selected zone")
	}

	record := Record{
		ID:    string(raw.ID),
		Zone:  zone,
		Name:  name,
		FQDN:  fullName + ".",
		Type:  recordType,
		Value: apiValue(recordType, raw.Content),
		TTL:   raw.TTL,
	}
	if recordType == "MX" || raw.Priority != 0 {
		priority := uint16(raw.Priority)
		record.Priority = &priority
	}
	if recordType == "URL" {
		record.Redirect = &Redirect{
			Type:        raw.RedirectType,
			Append:      raw.RedirectAppend,
			Title:       raw.RedirectTitle,
			Description: raw.RedirectDescription,
			Keywords:    raw.RedirectKeywords,
			FavIcon:     raw.RedirectFavIcon,
		}
	}
	return record, nil
}

func NewRecord(
	zone string,
	name string,
	recordType string,
	value string,
	ttl int,
	priority *uint16,
) (Record, error) {
	canonicalZone, err := NormalizeZone(zone)
	if err != nil {
		return Record{}, err
	}
	canonicalName, fqdn, err := NormalizeInputName(name, canonicalZone)
	if err != nil {
		return Record{}, err
	}
	recordType = strings.ToUpper(recordType)
	if !IsMutableType(recordType) {
		return Record{}, errors.New("record type must be A, AAAA, CNAME, TXT, or MX")
	}
	if err := validateTTL(ttl); err != nil {
		return Record{}, err
	}
	if recordType == "MX" && priority == nil {
		return Record{}, errors.New("priority is required for MX records")
	}
	if recordType != "MX" && priority != nil {
		return Record{}, errPriorityType
	}
	canonicalValue, err := inputValue(recordType, value)
	if err != nil {
		return Record{}, fmt.Errorf("invalid %s record value: %w", recordType, err)
	}
	return Record{
		Zone:     canonicalZone,
		Name:     canonicalName,
		FQDN:     fqdn,
		Type:     recordType,
		Value:    canonicalValue,
		TTL:      ttl,
		Priority: priority,
	}, nil
}

func IsMutableType(recordType string) bool {
	switch recordType {
	case "A", "AAAA", "CNAME", "TXT", "MX":
		return true
	default:
		return false
	}
}

func SortRecords(records []Record) {
	sort.Slice(records, func(i, j int) bool {
		left, right := records[i], records[j]
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		if left.Type != right.Type {
			return left.Type < right.Type
		}
		leftPriority, rightPriority := uint16(0), uint16(0)
		if left.Priority != nil {
			leftPriority = *left.Priority
		}
		if right.Priority != nil {
			rightPriority = *right.Priority
		}
		if leftPriority != rightPriority {
			return leftPriority < rightPriority
		}
		if left.Value != right.Value {
			return left.Value < right.Value
		}
		return left.ID < right.ID
	})
}

var errPriorityType = errors.New("priority is only valid for MX records")

func validateTTL(ttl int) error {
	if ttl < MinTTL || ttl > MaxTTL {
		return fmt.Errorf("TTL must be between %d and %d", MinTTL, MaxTTL)
	}
	return nil
}

// inputValue checks a value a person or script wants to write.
func inputValue(recordType, value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", errors.New("value is not valid UTF-8 text")
	}
	switch recordType {
	case "A":
		address, err := netip.ParseAddr(value)
		if err != nil || !address.Is4() {
			return "", errors.New("expected an IPv4 address")
		}
		return address.String(), nil
	case "AAAA":
		address, err := netip.ParseAddr(value)
		if err != nil || !address.Is6() || address.Zone() != "" {
			return "", errors.New("expected an IPv6 address")
		}
		return address.String(), nil
	case "CNAME", "MX":
		if value == "" || value != strings.TrimSpace(value) {
			return "", errors.New("target must be non-empty without surrounding whitespace")
		}
		if recordType == "MX" && value == "." {
			return value, nil
		}
		toASCII := idna.Lookup.ToASCII
		if recordType == "CNAME" {
			toASCII = asciiRecordName
		}
		ascii, err := toASCII(strings.TrimSuffix(value, "."))
		if err != nil {
			return "", err
		}
		ascii = strings.ToLower(ascii)
		if err := validateDomain(ascii, recordType == "CNAME"); err != nil {
			return "", err
		}
		return ascii + ".", nil
	case "TXT":
		return value, validateTXT(value)
	default:
		return "", fmt.Errorf("record type %s cannot be written", recordType)
	}
}

// validateTXT refuses values that INWX accepts but silently stores as
// something else. INWX drops control characters and surrounding whitespace,
// removes a quote at either end, and escapes the remaining bare quotes. Only
// a sequence of quoted strings keeps its quotes.
func validateTXT(value string) error {
	switch {
	case value == "":
		return errors.New("text must not be empty")
	case strings.ContainsFunc(value, unicode.IsControl):
		return errors.New("INWX removes control characters such as line breaks and tabs")
	case value != strings.TrimSpace(value):
		return errors.New("INWX removes whitespace at the start and end")
	case isQuotedSequence(value):
		return nil
	case strings.HasPrefix(value, `"`) || strings.HasSuffix(value, `"`):
		return errors.New("INWX removes quotes at the start and end; pass the text without them")
	}
	escaped := false
	for _, character := range value {
		if character == '"' && !escaped {
			return errors.New(`INWX changes quotes inside the text; write them as \"`)
		}
		escaped = character == '\\' && !escaped
	}
	if escaped {
		return errors.New(`a backslash starts an escape sequence; write a literal one as \\`)
	}
	return nil
}

// isQuotedSequence reports whether value is two or more quoted strings
// separated by single spaces, for example "first" "second".
func isQuotedSequence(value string) bool {
	parts := 0
	for {
		rest, ok := strings.CutPrefix(value, `"`)
		if !ok {
			return false
		}
		end, escaped := -1, false
		for index, character := range rest {
			if character == '"' && !escaped {
				end = index
				break
			}
			escaped = character == '\\' && !escaped
		}
		if end < 0 {
			return false
		}
		parts++
		value = rest[end+1:]
		if value == "" {
			return parts > 1
		}
		if value, ok = strings.CutPrefix(value, " "); !ok {
			return false
		}
	}
}

// apiValue brings values from INWX into the form used for output and
// comparison. INWX omits the final dot of target names.
func apiValue(recordType, value string) string {
	switch recordType {
	case "A", "AAAA":
		if address, err := netip.ParseAddr(value); err == nil {
			return address.String()
		}
	case "CNAME", "MX", "NS", "PTR", "ALIAS":
		return apiTarget(value)
	case "SRV":
		index := strings.LastIndexByte(value, ' ') + 1
		return value[:index] + apiTarget(value[index:])
	}
	return value
}

func apiTarget(value string) string {
	if value == "" || value == "." || strings.ContainsFunc(value, func(character rune) bool {
		return unicode.IsSpace(character) || unicode.IsControl(character)
	}) {
		return value
	}
	return lenientName(strings.TrimSuffix(value, ".")) + "."
}

// lenientName converts each label to lower-case ASCII and keeps labels that
// have no valid ASCII form.
func lenientName(name string) string {
	labels := strings.Split(name, ".")
	for index, label := range labels {
		if ascii, err := asciiRecordName(label); err == nil {
			label = ascii
		}
		labels[index] = strings.ToLower(label)
	}
	return strings.Join(labels, ".")
}

// ownerName checks a record name. A wildcard is valid as the first label.
func ownerName(name string) (string, error) {
	if name == "*" {
		return name, nil
	}
	wildcard := ""
	if rest, ok := strings.CutPrefix(name, "*."); ok {
		wildcard, name = "*.", rest
	}
	if strings.Contains(name, "*") {
		return "", errors.New("a wildcard must be the first label, as in * or *.sub")
	}
	ascii, err := asciiRecordName(name)
	if err != nil {
		return "", err
	}
	ascii = strings.ToLower(ascii)
	if err := validateDomain(ascii, true); err != nil {
		return "", err
	}
	return wildcard + ascii, nil
}

func asciiRecordName(name string) (string, error) {
	labels := strings.Split(name, ".")
	for index, label := range labels {
		if !strings.ContainsRune(label, '_') {
			ascii, err := idna.Lookup.ToASCII(label)
			if err != nil {
				return "", err
			}
			labels[index] = ascii
			continue
		}
		for _, character := range label {
			if character > 127 ||
				!(character == '_' ||
					character == '-' ||
					character >= 'a' && character <= 'z' ||
					character >= 'A' && character <= 'Z' ||
					character >= '0' && character <= '9') {
				return "", errors.New("underscore labels must contain ASCII letters, digits, hyphens, or underscores")
			}
		}
	}
	return strings.Join(labels, "."), nil
}

const maxNameLength = 253

func validateDomain(name string, allowUnderscore bool) error {
	if name == "" || len(name) > maxNameLength {
		return errors.New("domain length must be 1..253 bytes")
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 {
			return errors.New("domain labels must be 1..63 bytes")
		}
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return errors.New("domain labels cannot start or end with a hyphen")
		}
		for _, character := range label {
			if character >= 'a' && character <= 'z' ||
				character >= '0' && character <= '9' ||
				character == '-' ||
				allowUnderscore && character == '_' {
				continue
			}
			return errors.New("domain contains an invalid character")
		}
	}
	return nil
}
