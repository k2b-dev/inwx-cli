---
title: Read DNS state
navTitle: Read DNS
section: DNS
order: 50
description: List zones and inspect canonical DNS records without changing provider state.
tags: [zones, records, json]
updated: 2026-12-29
---

# Read DNS state

Read commands are non-interactive and never mutate provider state.

## List zones

```sh
inwx --environment ote dns zones list
inwx --json --environment ote dns zones list
```

## List all records in a zone

```sh
inwx --environment ote dns records list example.com
inwx --json --environment ote dns records list example.com
```

Names are canonicalized to lower-case ASCII with a trailing dot. The apex is
displayed as `@`. Provider IDs are strings in JSON even when INWX returns a
number.

Targets of `CNAME`, `MX`, `NS`, `PTR`, `ALIAS`, and `SRV` records end with a dot.
Names and values that have no canonical form are shown as INWX returned them.
Tables show control characters in escaped form, for example `\n`.

## Filter records

```sh
inwx --environment ote dns records list example.com --type MX
inwx --environment ote dns records list example.com --name www
inwx --environment ote dns records list example.com --name '*'
```

The type filter accepts every record type, including types that the CLI cannot
change. Name filters accept `@`, a wildcard, a relative name, or an absolute name
inside the selected zone. Quote a wildcard so that your shell does not expand
it.

`URL` records show the redirect settings of INWX in the JSON field `redirect`.
