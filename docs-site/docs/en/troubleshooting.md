---
title: Troubleshooting
navTitle: Troubleshooting
section: Operate
order: 80
description: Diagnose credential, environment, conflict, verification, and DNS propagation failures.
tags: [errors, conflicts, dns]
updated: 2026-12-29
---

# Troubleshooting

## Credentials work on inwx.de but not OT&E

Production and OT&E are separate systems. Register and confirm an OT&E account,
then provide its credentials while selecting `--environment ote`.

## Both direct and file variables are set

Unset one source. The CLI refuses ambiguous precedence:

```sh
unset INWX_PASSWORD
export INWX_PASSWORD_FILE="$HOME/.config/inwx/password"
```

## Apply reports a conflict

The zone changed after the preview, the selected ID disappeared, or another
record now violates a duplicate or CNAME constraint. No write was sent. Re-read
the complete zone, inspect the change, and generate a new preview. Never reuse
the old token.

The token also belongs to one account. A preview made with other credentials
cannot be applied.

## A write returns an API error

Exit 4 after `--apply` means that INWX refused the change or that no request
reached INWX. The record is unchanged. Correct the cause and start with a new
preview. There are two exceptions. If the result could not be written, the
message says that the change was applied. If a restore stops, the error lists
what was created before.

## The outcome is unknown

Exit 6 means that the write was sent but the requested state could not be
confirmed. INWX may still process the request. Read the zone again before you
decide whether another operation is safe. Do not repeat the write blindly.

## A text value is refused

INWX removes or changes some characters in TXT values. The error names the
reason. Most often the value was copied together with its surrounding quotes.
Pass the text without them. See
[Text values](/en/dns-mutations#text-values).

## A global flag is not recognized

`--json`, `--environment`, `--timeout`, and `--retries` belong before the command:

```sh
inwx --json --environment ote dns zones list
```

## The login fails although the credentials are correct

Exit 3 means that INWX refused the credentials. Exit 4 during login means that
INWX was not reachable or did not answer in time. Try again later or raise
`--timeout`.

## The API state is correct but DNS still differs

API verification and DNS propagation are different checks. Query the
authoritative nameservers, inspect TTLs, and allow for propagation. Do not
repeat a mutation solely because a recursive resolver still has cached data.

## Restore stops at the same record every time

INWX refuses this record, and restore stops at the first error. The error lists
the record. Create it by hand in another form, or remove it from a copy of the
export and run the preview again.

## A record is visible but cannot be changed

Unfiltered inventory preserves unsupported and provider-managed record types.
The mutation commands intentionally reject types outside `A`, `AAAA`, `CNAME`,
`TXT`, and `MX`.
