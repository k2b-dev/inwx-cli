# v0.2 command and INWX provider contract

Status: accepted for implementation on 2026-12-29. It replaces the v0.1
contract of 2026-07-26.

This document is the product contract for `inwx` v0.2. A command that behaves
differently is a bug unless this contract is deliberately revised.

`inwx` is an unofficial community CLI. It is not affiliated with, endorsed by,
maintained by, or supported by INWX GmbH. Official services and support are
available at <https://www.inwx.com/>.

## Scope

v0.2 manages individual A, AAAA, CNAME, TXT, and MX records in existing INWX
nameserver zones. It exports complete zones, compares an export with the
current state, and creates records that are missing compared with an export.
Read-only inventory includes every record type returned by INWX so unsupported
existing data is visible and can be preserved.

It does not register or transfer domains, create zones, manage contacts,
billing, DNSSEC, nameserver delegation, bulk desired state, ACME, background
reconciliation, or provider accounts. Future capabilities may add another
top-level command, but v0.2 contains no abstractions or placeholder commands
for them.

## Client decision

The CLI uses a small direct INWX JSON-RPC client built from the Go standard
library. It does not use `github.com/libdns/inwx` at runtime.

The maintained provider was evaluated at commit
`1493d22fe1f9d1975c2110127087b89808c12fbf` (2026-03-16). It correctly
implements authentication, TOTP, zone pagination, and common record conversion,
but cannot satisfy this CLI's mutation safety contract:

- `GetRecords` receives provider record IDs and discards them when converting
  to `libdns.Record`.
- `SetRecords` selects by name and type. It creates a record when none exists
  and rejects duplicates only after lookup.
- `DeleteRecords` selects by name, type, and content and deletes every matching
  record.
- The provider owns its unexported transport, so an ID-preserving extension
  would duplicate authentication and record requests.

Using the provider plus a side client would therefore add a dependency and two
stateful sessions without retaining its main abstraction. The direct client is
limited to `account.login`, `account.unlock`, `account.logout`,
`nameserver.list`, `nameserver.info`, `nameserver.createRecord`,
`nameserver.updateRecord`, and `nameserver.deleteRecord`.

The client follows INWX's JSON-RPC envelope rather than JSON-RPC 2.0: requests
contain `method` and `params`; authentication state is held in the HTTP cookie
jar. Response codes from 1000 through 1500 inclusive are successful. Every
other code is an API error and retains `code`, `msg`, `reasonCode`, and
`reason` after redaction.

Sources:

- <https://github.com/libdns/inwx>
- <https://github.com/inwx/python-client>
- <https://www.inwx.com/en/offer/api>

## Command grammar

Global flags precede the command:

```text
inwx [--json] [--environment production|ote] [--timeout 20s] [--retries 2] <command>
```

Commands:

```text
inwx version
inwx auth check
inwx dns zones list
inwx dns records list <zone> [--type <type>] [--name <name>]
inwx dns records create <zone> --type <type> --name <name> --value <value>
    [--ttl <seconds>] [--priority <0..65535>] [--expect <token>] [--apply]
inwx dns records update <zone> --id <id>
    [--name <name>] [--value <value>] [--ttl <seconds>]
    [--priority <0..65535>] [--expect <token>] [--apply]
inwx dns records delete <zone> --id <id> [--expect <token>] [--apply]
inwx dns export <zone>... | --all
inwx dns diff <file> [<zone>...]
inwx dns restore <file> <zone> [--expect <token>] [--apply]
```

`--help` is valid at the root, group, and command levels, also after other
flags. `-h` aliases `--help`. There are no other short flags. Unknown flags,
extra positional arguments, and missing values fail with exit 2. The error for
a global flag after the command says where the flag belongs.

`--type` accepts any record type, not only the ones the CLI can change.

All input that can be checked without INWX is checked before the login.

The default TTL for create is 3600 seconds. Update preserves every omitted
field. It requires at least one field flag. Priority is required for MX create,
optional for MX update, and invalid for other types.

`--value-file <path>` and `--value-stdin` are mutually exclusive alternatives
to `--value`. They exist for automation that must keep transient DNS values out
of process arguments. Exactly one value source is required for create. At most
one is accepted for update.

## Environment and credentials

The environment is selected in this order:

1. `--environment`
2. `INWX_ENVIRONMENT`
3. `production`

Only `production` and `ote` are valid. They map to fixed endpoints:

```text
production  https://api.domrobot.com/jsonrpc/
ote         https://api.ote.domrobot.com/jsonrpc/
```

The public CLI accepts no arbitrary endpoint. Tests inject an HTTP handler
internally.

Credentials are read independently for username, password, and optional shared
secret:

```text
INWX_USERNAME          INWX_USERNAME_FILE
INWX_PASSWORD          INWX_PASSWORD_FILE
INWX_SHARED_SECRET     INWX_SHARED_SECRET_FILE
```

For each pair, setting both variables is a configuration error. `_FILE` does
not silently override an environment value. A credential file must be a
regular file no larger than 64 KiB. One trailing LF or CRLF is removed; other
bytes are preserved. Empty username and password values fail before any
network request. The shared secret is optional unless INWX requests
`GOOGLE-AUTH`.

Passwords and TOTP shared secrets have no command-line flags, config files, or
debug representation. Error text redacts all loaded credential values. An error
about a `_FILE` variable names the variable but not its value. The CLI does not
load `.env` files.

## Transport, timeout, and retry rules

The default command deadline is 20 seconds. `--timeout` accepts Go duration
syntax from one second through five minutes. For `export` and `diff` the
deadline applies to the login with the zone list and then to each zone. For
`restore` it applies to the preview read and then to each created record.
Waiting for `--value-stdin` counts toward the deadline.

SIGINT cancels the context and exits 130. If a write was already sent, the CLI
still performs the re-read described below and adds its result to the message.
This also applies when SIGINT arrives during the re-read of a confirmed write.
A second SIGINT ends the process immediately.

`--retries` accepts 0 through 5 and defaults to 2. Read-only calls may retry
after a transport error that produced no response, HTTP 429, or HTTP 502, 503,
or 504. Delays are deterministic: 250 ms, 1 s, then 2 s, capped at 2 s.
`Retry-After` is honored when it is an integer number of seconds. If the wait
does not fit into the remaining deadline, the command fails at once with the
original error.

Login may retry under the same rules. Only a refusal by INWX or an unusable
two-factor setup is an authentication error. HTTP, network, and timeout errors
during login are API errors. Logout is best effort and never hides the
command's primary result.

Create, update, and delete calls never retry automatically. The CLI knows that
a write had no effect when INWX answers with an API error, when the HTTP status
is 4xx other than 408, or when no connection was established. These cases exit
4. Every other error leaves the outcome open. The CLI then re-reads the zone
with its own deadline of 10 seconds, independent of the command deadline and
SIGINT:

- the requested state is present: success with `recovered: true`;
- anything else: exit 6 with the message `outcome unknown`.

It never submits a second mutation.

The HTTP client:

- uses a private cookie jar and no ambient browser cookies;
- requires HTTPS for fixed public endpoints;
- rejects non-2xx HTTP status after applying the retry rules;
- limits response bodies to 4 MiB;
- closes every response body;
- rejects malformed JSON and missing response codes.

## Normalized DNS model

JSON record IDs are strings even when INWX serializes a numeric-looking value.
Every record contains:

```json
{
  "id": "12345",
  "zone": "example.com.",
  "name": "@",
  "fqdn": "example.com.",
  "type": "MX",
  "value": "mail.example.net.",
  "ttl": 3600,
  "priority": 10
}
```

Normalization rules:

- Input is strict, reading is lenient. Rules for input never make existing data
  unreadable. When a name or target returned by INWX has no canonical form, the
  affected label or value is emitted as INWX returned it, with names and targets
  in lower case.
- Reading fails only for a missing ID or type, a duplicate ID, a priority above
  65535, a name outside the zone, or a wrong record count. The error names the
  record.
- Zones are converted with the IDNA lookup profile, lower-cased, and emitted
  with one trailing dot.
- A record name may be `@`, relative to the zone, or a fully-qualified name
  inside the zone. The canonical `name` is `@` or a lower-case relative name.
  `fqdn` always has one trailing dot.
- A name outside the selected zone is invalid. Empty labels and consecutive
  dots are invalid. A wildcard is valid only as the complete first label, as in
  `*` or `*.sub`.
- Input must be valid UTF-8.
- A, AAAA, CNAME, and MX values are parsed by type. Addresses use canonical
  `netip` text without an IPv6 zone. CNAME and MX targets use IDNA, lower case,
  and one trailing dot. The MX target `.` means that the name accepts no mail.
- NS, PTR, ALIAS, and SRV targets are emitted in lower case with one trailing
  dot. INWX omits that dot. SOA and all other types keep their API content.
- TXT values use the form INWX stores. A backslash starts a zone-file escape
  sequence, so a literal backslash is `\\` and a literal quote is `\"`. TXT values
  are never IDNA-normalized.
- INWX stores some TXT values differently from the request. The CLI refuses
  them: empty text, control characters, whitespace at the start or end, a quote
  at the start or end, an unescaped quote inside, and an open escape sequence.
  The one exception is a sequence of two or more quoted strings separated by
  single spaces, which INWX stores unchanged.
- Types are emitted as upper-case text. Create and update are limited to A,
  AAAA, CNAME, TXT, and MX.
- URL records carry their INWX settings in `redirect` with `type`, `append`,
  `title`, `description`, `keywords`, and `fav_icon`.
- TTL input is an integer from 300 through 2764800 seconds, the range INWX
  accepts.
- MX priority is an integer from 0 through 65535. Read-only foreign types retain
  a non-zero API priority; priority is otherwise omitted from JSON. Mutations
  accept priority only for MX.
- Output is sorted by canonical name, type, priority, value, then ID.

The API representation uses the absolute name without a trailing dot and
separate `content`, `ttl`, and `prio` fields. Conversion occurs only at the API
boundary.

## Pagination and completeness

`nameserver.list` starts at page 1 with `pagelimit=100` and continues until the
number of distinct returned zones equals `resData.count`. An empty page before
that point, a repeated page, a changing total count, or more than 10,000 zones
is an API error.

`nameserver.info` returns `resData.count` and `resData.record` without a
documented paging contract. The CLI requires the count to equal the record
array length and refuses to act on a partial response.

A list response without `count` is an API error, even with a success code. It
never counts as an empty zone or account. A response that is not valid UTF-8 is
an API error too.

Duplicate zones or record IDs in one response are API errors.

## Output contract

Human output is a deterministic table on stdout. Diagnostics and errors go to
stderr. Output contains no color. Control characters in names and values are
escaped in tables and lists.

A command whose output could not be written exits 4, also when the reader closed
the pipe. After a verified write the message says that the change was applied.

`--json` emits one compact JSON object followed by LF. Successful data goes to
stdout; errors use the same envelope on stderr and leave stdout empty.

Success:

```json
{
  "schema_version": "inwx.cli/v1",
  "command": "dns.records.list",
  "environment": "ote",
  "ok": true,
  "data": {}
}
```

Error:

```json
{
  "schema_version": "inwx.cli/v1",
  "command": "dns.records.update",
  "environment": "ote",
  "ok": false,
  "error": {
    "kind": "conflict",
    "message": "record changed since preview"
  }
}
```

Keys shown above are mandatory. Command-specific `data` is an object, including
for lists. Optional error fields are `api_code`, `reason_code`, and `details`.
`command` is empty when the arguments name no known command. No error field
contains credentials, cookies, raw HTTP requests, or raw responses. Redaction
happens at the single place where errors are written.

Exit codes:

```text
0    success, including a preview that made no mutation
1    diff found differences
2    command usage or local DNS validation error
3    credential, environment, or authentication error
4    INWX API, HTTP, timeout, response-shape, or output error
5    mutation precondition conflict
6    verification failed or the outcome of a write is unknown
130  interrupted by SIGINT
```

## Mutation protocol

Mutations are never interactive and are never presented as transactional.
Create, update, and delete affect exactly one record. Restore creates several
records and is described separately.

### Preview

Without `--apply`, create, update, and delete:

1. authenticate;
2. fetch the complete zone;
3. resolve an update or delete only by exact ID;
4. validate DNS constraints and duplicates;
5. emit a deterministic before/after diff;
6. emit `applied: false` and an `expect` token;
7. exit 0 without a mutation call.

The token is lower-case hex SHA-256 over the JSON encoding of:

```text
inwx.cli/v1 + NUL + environment + NUL + username + NUL + zone + NUL
    + operation + NUL + canonical relevant current state + NUL
    + canonical requested state
```

The username binds a preview to one account. It never appears in output.

Object keys and record arrays use the canonical order defined above. The
relevant current state is the exact ID record for update/delete. For create it
is every record at the owner name, because CNAME exclusivity can conflict with
other types.

### Apply

`--apply` requires `--expect`. Apply:

1. repeats the full preview read and normalization;
2. recomputes the token and compares it in constant time;
3. exits 5 without mutation when it differs;
4. prints/emits the same diff;
5. submits exactly one mutation request;
6. re-reads the complete zone;
7. verifies the requested record state;
8. emits `applied: true`, `verified: true`, and the final record or deleted ID.

Create conflicts when a record with the same name, type, and value exists,
whatever its TTL or priority. INWX applies the same rule and ignores case. The
CLI also rejects CNAME coexistence, which INWX does not: a CNAME owner cannot
have another CNAME or any other record type, and no CNAME may be added where
other records exist.

Update and delete fail when the ID is absent or duplicated. Update validates
and sends only the fields that change. INWX keeps the ID and every omitted
field, so an existing value that would not be valid input stays untouched. The
duplicate and CNAME rules apply when the name or value changes. A request that
normalizes to no change is a successful no-op preview; `--apply` sends no
mutation and reports `applied: false`.

Delete requires the exact ID both in preview and apply. Name, type, or content
never select a destructive target.

Verification is against the INWX control-plane API. Output includes canonical
`fqdn`, type, value, and the selected environment so an operator can perform an
authoritative DNS query separately. DNS propagation is not claimed to be
instantaneous.

## Export, diff, and restore

### Export

`export` reads the zone list once and then each selected zone in one session.
It always writes JSON: the success envelope with `command` `dns.export`.
`--json` writes it on one line, otherwise it is indented. `data` contains
`exported_at` in UTC and `zones` with `name`, `type`, and `records`. The export
contains no account name.

An export is complete or it fails. If one zone cannot be read, stdout stays
empty and the error names the zone.

### Reading an export

`diff` and `restore` read the file before they contact INWX. They refuse a file
that is incomplete, has another schema version, contains a zone or record ID
twice, is not valid UTF-8, or contains a record that is not in canonical form.
They also refuse a file from the environment that is not selected.

### Diff

`diff` compares name, type, value, TTL, priority, and `redirect`. It ignores
record IDs and SOA records, because both change when a zone moves to another
account. Without zone arguments it compares every zone in the file.

Each zone has a `status`: `identical`, `different`, or `missing` when the
account has no such zone. `missing` lists records that only the file has,
`extra` lists records that only the account has, and `changed` pairs records
with the same name, type, and value but other settings. Zones that only the
account has are not reported. Exit 0 means identical, exit 1 means different.

### Restore

`restore` works on one existing zone. It creates records that `diff` reports as
missing. It never changes or deletes a record. The preview lists in `create`
what would be created, and in `skipped` each missing record it leaves alone
with a reason:

- the type is not A, AAAA, CNAME, TXT, or MX;
- the record conflicts with the duplicate or CNAME rule;
- the value, name, or TTL is one that the CLI does not accept for new records.

Targets with underscores are accepted for CNAME and MX, because INWX stores
them.

The token uses the operation `restore`, the complete current zone without SOA,
and the list of records to create. Apply repeats the preview and compares the
token. It then creates the records one after the other and stops at the first
error. Afterwards it re-reads the zone once.

Success means that every planned record exists. Otherwise stdout stays empty
and `error.details.records` lists an `outcome` for each planned record:
`created`, `not_created`, or `unknown`. The command exits 6 when an outcome is
unknown, 130 after SIGINT, and 4 in all other cases. A new preview continues
with the records that are still missing.

## Live OT&E evidence

On 2026-07-26 a credential-redacted probe against
`https://api.ote.domrobot.com/jsonrpc/` observed:

- `account.login`: code 1000;
- `nameserver.list`: code 1000 with a zero-zone new account;
- `account.logout`: code 1500.

After an exact preview, a second probe with an explicit `--apply` created one
uniquely named disposable OT&E MASTER zone and representative A, AAAA, CNAME,
TXT, and MX records using documentation-only values. `nameserver.info`
returned all five records with stable string-convertible IDs and exactly these
fields:

```text
content id name prio ttl type
```

The probe compared every name, type, content, TTL, priority, and returned ID,
then deleted the complete disposable zone. A final `nameserver.list` verified
cleanup. No production endpoint was called, and the OT&E account returned to
zero zones.

Credential-free response fixtures live in `internal/inwx/testdata`. They model
string record IDs and the complete required fields for A, AAAA, CNAME, TXT, and
MX.

The implemented CLI was then exercised against a fresh disposable OT&E zone.
For one unique TXT record, create, update, and delete each ran as a separate
preview and apply with the preview's exact token. Every apply used one mutation
request, re-read the complete zone, and verified the requested state. The
record and disposable zone were deleted, and a final zone listing verified
that the account again contained zero zones.

On 2026-12-29 the v0.2 rules were checked against a disposable OT&E zone:

- INWX accepts wildcards, null MX, MX targets with underscores, and CNAME
  records next to other records.
- INWX rejects a TTL outside 300 through 2764800, empty TXT content, and a
  second record with the same name, type, and value, even with another TTL,
  priority, or letter case.
- INWX returns NS, PTR, ALIAS, CNAME, and MX targets without a trailing dot. SRV
  content keeps the form it was created with.
- INWX changes TXT content as described above. The value `a \"b\"` was stored
  as `a \"b\`, and the test nameserver returned no answer for that name.
- `nameserver.updateRecord` keeps omitted fields.
- URL records return `urlRedirectType`, `urlAppend`, `urlRedirectTitle`,
  `urlRedirectDescription`, `urlRedirectKeywords`, and `urlRedirectFavIcon`.

The CLI then exported the zone with 95 records. After the zone had been deleted
and created again, `restore` created 63 records and listed the others with
reasons. A second run was interrupted. It reported 18 created records, exactly
18 existed, and a new preview created the remaining 45. The zone was deleted
afterwards.

It is not known whether INWX accepts the same TOTP code twice within 30
seconds. The test account does not use two-factor authentication.
