---
title: Change DNS safely
navTitle: Safe changes
section: DNS
order: 60
description: Preview, authorize, apply, and verify one exact DNS record change.
tags: [preview, apply, expect]
updated: 2026-12-29
---

# Change DNS safely

Each command changes at most one record. A preview and an apply are separate
API sessions; they are not presented as a transaction.

## 1. Read current state

```sh
inwx --json --environment ote dns records list example.com --name www
```

For update or delete, retain the exact `id` from this response.

## 2. Preview the exact change

Create:

```sh
inwx --json --environment ote dns records create example.com \
  --type A --name www --value 192.0.2.10 --ttl 3600
```

Update:

```sh
inwx --json --environment ote dns records update example.com \
  --id 12345 --value 192.0.2.20 --ttl 3600
```

Delete:

```sh
inwx --json --environment ote dns records delete example.com --id 12345
```

The preview returns canonical `before` and `after` records, `applied: false`,
and a lower-case SHA-256 `expect` token. It performs no mutation. The token is
valid only for the same account, environment, and zone state.

An update checks and sends only the fields you name. INWX keeps the others.

## 3. Authorize and apply that preview

Review the exact environment, zone, provider ID, before state, and after state.
After the specific change is authorized, repeat the same command with the
fresh token:

```sh
inwx --json --environment ote dns records update example.com \
  --id 12345 --value 192.0.2.20 --ttl 3600 \
  --expect '<token-from-preview>' --apply
```

The CLI re-fetches the zone and compares the token in constant time. Concurrent
drift causes exit 5 before a write. Mutation requests are submitted once and
are never retried automatically.

## 4. Verify

After the write, the CLI re-reads the complete zone and requires the requested
state. The successful response contains `applied: true`, `verified: true`, and
the final record or deleted ID.

The CLI also performs this re-read when the response was lost, the deadline
expired, or you pressed Ctrl+C. If it finds the requested state after a lost
response, the change succeeded and the response contains `recovered: true`.
After Ctrl+C the message names the result and the exit code is always 130. If it does not find the requested
state, the command exits 6 with `outcome unknown`. Read the zone before you try
again.

API verification does not claim immediate DNS propagation. Query an
authoritative server separately:

```sh
dig NS example.com
dig @authoritative-server.example A www.example.com +short
```

## Value sources

Use exactly one source for create and at most one for update:

```sh
inwx --json --environment ote dns records create example.com \
  --type TXT --name _verification --value-file /secure/path/value

printf '%s' 'transient-value' |
  inwx --json --environment ote dns records create example.com \
    --type TXT --name _verification --value-stdin
```

`--value-file` and `--value-stdin` keep transient values out of process
arguments. The exact value still appears in the required preview diff on
standard output; handle that output as sensitive when appropriate.

## Supported mutations

Create and update accept `A`, `AAAA`, `CNAME`, `TXT`, and `MX`. TTL must be
between 300 and 2764800. MX requires priority from 0 through 65535;
priority is invalid for other supported types. The MX target `.` declares that a
name accepts no mail.

INWX stores a name, type, and value only once, even with another TTL or
priority. The CLI reports such a duplicate as a conflict. It also refuses a CNAME
next to other records.

A record name can be a wildcard. The `*` must be the complete first label:

```sh
inwx --environment ote dns records create example.com \
  --type A --name '*.apps' --value 192.0.2.10
```

## Text values

INWX accepts some TXT values but stores something else. The CLI refuses them
before it writes:

- empty text and control characters such as tabs or line breaks;
- whitespace at the start or end;
- a quote at the start or end, so pass `v=spf1 -all` without quotes;
- a quote inside the text without a backslash, so write `\"`.

A backslash starts an escape sequence. Write `\\` for a literal backslash. INWX
splits long text itself. To choose the parts yourself, pass a sequence such as
`"first" "second"`.

## Limits

Delete and update require an exact ID. The CLI does not change `NS`, `SOA`,
DNSSEC, or other record types, and it does not delete by name or value. To
create many missing records at once, see
[Export and restore](/en/export-and-restore).
