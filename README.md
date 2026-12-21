# DiveSSI MCP

An independent, **read-only Go MCP server** for your own MySSI / DiveSSI logbook. It runs over **stdio** using the official Go MCP SDK; it does not listen on a network port.

| Tool | What it returns |
| --- | --- |
| `list_dives` | Active dive summaries, newest first, with an active total, offset, and `has_more`. Optional `limit` (1–100, default 25) and `offset` (default 0). |
| `get_dive` | One active dive by its SSI **server ID** from `list_dives`, not by its dive number. |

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

## API status and scope

This is **unofficial** and not affiliated with, endorsed by, or supported by Scuba Schools International or HEAD Watersports. It implements a small read-only subset of the wire contract documented by [agrippa1994/divessi-client](https://github.com/agrippa1994/divessi-client/tree/0039646e6c71aa237bb9766176f1c5ae5bde906f). The service can change or restrict access. Use it only with your own or explicitly authorized account.

This initial version is tested against synthetic HTTP fixtures. Successful authentication and live logbook reads have **not** been independently validated against an SSI account. No create, update, delete, import, or bulk-sync actions are implemented.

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
