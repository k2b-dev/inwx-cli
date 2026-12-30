# inwx v0.2.0

## New

- `inwx dns export` saves one, several, or all zones to a JSON file with a
  single login.
- `inwx dns diff` compares an export with the current state and exits 1 when it
  finds a difference.
- `inwx dns restore` creates the records that are missing compared with an
  export. It needs a preview token and never changes or deletes a record.
- Wildcard names such as `*` and `*.apps` can be created and changed.
- The MX target `.` can be set for names that accept no mail.
- `--type` filters by every record type.

## Fixed

- One unusual record no longer makes a whole zone unreadable or blocks changes
  to other records.
- After a timeout or Ctrl+C the CLI checks whether the write arrived. If it
  cannot tell, it reports `outcome unknown` and exits 6.
- An update checks and sends only the fields you name.
- TXT values that INWX would store differently are refused before the write.
  This includes values with surrounding quotes.
- An outage during login exits 4 instead of 3.
- A preview token works only for the account it was created with.
- Credentials are redacted in every error path.
- `--value-stdin` stops on Ctrl+C and after `--timeout`.
- Lost output is an error in every command, also when the reader closed the pipe.
- A response without data is an error and no longer looks like an empty zone.
- The text output of an applied change shows the stored record with its ID.

## Check your scripts

- Targets of `NS`, `PTR`, `ALIAS`, and `SRV` records now end with a dot, as `CNAME`
  and `MX` targets already did.
- `dns diff` uses the new exit code 1. Exit code 6 now also means that the
  outcome of a write is unknown.
- The highest accepted TTL is 2764800 seconds, the limit of INWX.
- A record with the same name, type, and value but another TTL is a conflict.
- Preview tokens from v0.1 are not valid.
- Building from source requires Go 1.26 or newer.

Release archives contain the CGO-free `inwx` binary, the MIT license, and the
agent skill. `checksums.txt` is authenticated by the attached keyless Cosign
signature and certificate.

> **Unofficial community project:** This project is not affiliated with,
> endorsed by, maintained by, or supported by INWX GmbH. For official INWX
> services and support, visit [inwx.com](https://www.inwx.com/).
