# DiveSSI MCP

An independent **Go MCP server** for your own MySSI / DiveSSI logbook. It runs over **stdio** using the official Go MCP SDK; it does not listen on a network port.

| Tool | What it returns |
| --- | --- |
| `list_dives` | Active dive summaries, newest first, with an active total, offset, and `has_more`. Optional `limit` (1–100, default 25) and `offset` (default 0). |
| `get_dive` | One active dive by its SSI **server ID** from `list_dives`, not by its dive number. |
| `create_dive` | Create one real dive. Requires the actual date, local entry time, maximum depth and duration. Do not invent missing data. |
| `edit_dive` | Apply a bounded `changes` object to one active dive by SSI server ID, preserving unrelated server fields. |
| `remove_dive` | Request a soft deletion by SSI server ID, without requesting a profile count reset. |

Summaries contain the server ID, date, entry time, maximum depth in metres, duration in minutes and site ID when available. Free-text notes and personal profile data are deliberately excluded. A missing or malformed upstream logbook is reported as an error, not as zero dives.

## Build and connect

Requires Go 1.26.12 or later. Build a binary and configure your MCP client to launch it over stdio:

```sh
go build -trimpath -o ./bin/divessi-mcp .
```

For example, with [Hermes Agent](https://hermesagent.com/docs/user-guide/features/mcp):

```sh
hermes mcp add divessi --command /absolute/path/to/bin/divessi-mcp
```

Supply credentials **only in the MCP subprocess environment**, using your MCP client's secret injection or a local launcher that reads them from a secret store:

- `DIVESSI_TOKEN`: an existing, authorized SSI session token (preferred if already available); or
- `DIVESSI_LOGIN` and `DIVESSI_PASSWORD`: your own SSI account credentials.

Login is lazy. A token obtained by this process is kept in memory only; restart with fresh credentials or a fresh token if the session expires. Tool discovery does not contact SSI. Don't put credentials in tool arguments, command-line flags, version control, or logs. The upstream API puts credentials and tokens in query strings; the client refuses redirects, disables environment proxies, and does not return raw URLs, transport errors, or response bodies to the model.

## Enable writes locally (optional)

Writes are disabled by default. To enable them on a Linux desktop, install Zenity at `/usr/bin/zenity` and configure `DIVESSI_WRITE_DIR` in the MCP subprocess environment to point to a dedicated, absolute, private directory you create yourself (`mkdir -m 700 /absolute/path/to/private-write-journal`). The subprocess needs access to your graphical session. Do not use a network share or share the directory with another account. Only launch this MCP with a client and local desktop you trust.

Review the exact target and requested saved values in the **local** dialog. Type `allow_once` there to approve one mutation. There is no tool argument or chat response that suppresses this prompt. Edits and removals require a readable active record and a fresh snapshot before sending. Creation blocks an existing active dive at the same date and entry time. A save counts as successful only after a separate authenticated read sees the exact expected result. If the outcome is uncertain, a `pending` file freezes further writes across process restarts. Inspect the SSI logbook before manually resolving the journal; never clear it just to retry an unclear submission. A missing record alone does not confirm removal; an observed deletion marker is required.

### Preapprove one exact create from the local host

For a create already reviewed and explicitly authorized outside the popup, a trusted local operator can place `approve-once.json` (mode `0600`) in the private journal directory. It accepts `action: "allow_once"`, `preview_sha256` (the lowercase SHA-256 of the exact UTF-8 local confirmation text), and an RFC 3339 `expires_at` no more than five minutes ahead. The account and all create fields are part of the preview. The server consumes the file before sending, and expires or rejects mismatched permits. This is not an MCP tool argument and does not apply to edits or removals. The pending journal and read-back checks still apply.

## API status and scope

This is **unofficial** and not affiliated with, endorsed by, or supported by Scuba Schools International or HEAD Watersports. It implements a small subset of the wire contract documented by [agrippa1994/divessi-client](https://github.com/agrippa1994/divessi-client/tree/0039646e6c71aa237bb9766176f1c5ae5bde906f). The service can change or restrict access. Use it only with your own or explicitly authorized account.

The read and write paths are tested against synthetic HTTP fixtures, including an uncertain save and the resulting write freeze. Authentication, live reads, and a single create with exact read-back have also been verified against an authorized SSI account. Edit and removal have not been tested against a live account. Bulk imports are not implemented.

## Verification

```sh
go mod verify
go test ./...
go test -race ./...
go vet ./...
go build -trimpath -o ./bin/divessi-mcp .
python3 scripts/stdio_smoke.py ./bin/divessi-mcp
```

The tests exercise the real MCP tool handlers against synthetic upstream responses. The compiled-process smoke test uses no SSI credentials and makes no SSI request.
