---
title: Export and restore zones
navTitle: Export and restore
section: DNS
order: 65
description: Save zones to a file, find differences, and move records to another account.
tags: [export, backup, diff, restore, migration]
updated: 2026-12-29
---

# Export and restore zones

An export is a JSON file with every record of the selected zones. You can compare
it with the current state at any time and create records that are missing.

## Export zones

```sh
inwx --environment production dns export --all > zones.json
inwx --environment production dns export example.com example.net > two-zones.json
```

The command logs in once and reads one zone after the other. `--timeout` applies
to each zone. The export is complete or the command fails: if one zone cannot be
read, it writes nothing to standard output and names the zone in the error.

The file contains every record value but no account name and no credentials.

## Compare an export with the current state

```sh
inwx --environment production dns diff zones.json
inwx --environment production dns diff zones.json example.com
```

The output lists each zone as `identical`, `different`, or `missing`. For
different zones it shows:

| Mark | Meaning |
| --- | --- |
| `- missing` | The record is in the file but not in the account. |
| `+ extra` | The record is in the account but not in the file. |
| `~ saved`, `~ current` | Name, type, and value match, but the TTL, priority, or redirect settings differ. |

Record IDs and `SOA` records are ignored because both change when a zone moves to
another account. Zones that exist only in the account are not listed.

The command exits 0 when everything matches and 1 when it finds a difference, so
you can use it in a scheduled check.

## Restore missing records

Preview first:

```sh
inwx --environment production dns restore zones.json example.com
```

The preview lists the records it would create. It also lists each missing record
it would skip, with the reason. Then repeat the command with the token:

```sh
inwx --environment production dns restore zones.json example.com \
  --expect '<token-from-preview>' --apply
```

Restore works on one zone at a time. It creates `A`, `AAAA`, `CNAME`, `TXT`, and
`MX` records and never changes or deletes a record. It creates one record after
the other and stops at the first error. The error then lists each record as
`created`, `not_created`, or `unknown`. A new preview continues with the records
that are still missing.

## Move a zone to another account

1. Export the zone with the credentials of the old account.
2. Create the zone in the new account on the INWX website. The CLI does not
   create zones.
3. Switch to the credentials of the new account and restore the zone.
4. Create the skipped records on the INWX website, for example `SRV` or `CAA`.
5. Run `dns diff`. The new account is ready when only expected differences
   remain, such as other name servers in `NS` records.
6. Compare the answers of both sets of name servers before you change the
   delegation:

```sh
dig @old-nameserver.example www.example.com A +short
dig @new-nameserver.example www.example.com A +short
```

Keep the old zone until the TTL of the old `NS` records has expired.

An export from OT&E works only with `--environment ote`, and an export from
production only with `--environment production`.
