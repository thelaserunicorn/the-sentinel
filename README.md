# The Sentinel

## A minimal but polished HTTP/HTTPS uptime monitor, built with Go, SQLite,
and a server-rendered Tailwind UI inspired by Anthropic's design language.

![The Sentinel dashboard](https://placeholder)

## What it does

- Watches a list of `http://` and `https://` endpoints.
- Probes each one every 10 seconds using a goroutine per monitor.
- Records **UP** / **DOWN** outcomes in SQLite (last 10 checks per monitor).
- Renders a calm, whitespace-heavy dashboard with a 10-square uptime strip
  for each monitor.

It deliberately omits everything the spec calls out as non-goals: no auth,
no TCP/ICMP, no alerts, no metrics export, no React, no router library.

## Quick start (Docker)

```bash
docker compose up --build
```

Then open <http://localhost:8080>.

The SQLite file lives in a named Docker volume (`sentinel-data`) and
survives `docker compose down`.

## Local dev (no Docker)

```bash
# 1. Compile the Tailwind CSS once (or use the binary below for watch mode).
./scripts/build-css.sh

# 2. Run the server.
go run ./cmd/server \
  -addr :8080 \
  -db   ./data/sentinel.db
```

Open <http://localhost:8080>.

### CLI flags

| Flag         | Default                  | Meaning                              |
| ------------ | ------------------------ | ------------------------------------ |
| `-addr`      | `:8080`                  | HTTP listen address                  |
| `-db`        | `./data/sentinel.db`     | SQLite file path                     |
| `-templates` | `./web/templates`        | Template directory                   |
| `-static`    | `./web/static`           | Static asset directory               |
| `-period`    | `10s`                    | How often to probe every monitor     |
| `-timeout`   | `6s`                     | Per-probe HTTP timeout               |

## Project layout

```
cmd/server/        Program entry point
internal/
  handlers/        net/http handlers + template glue
  monitor/         HTTP probe logic
  scheduler/       Polling loop, goroutine fan-out
  storage/         SQLite schema + CRUD
web/
  templates/       base.html, dashboard.html, form.html
  static/
    src/input.css  Tailwind entry
    css/app.css    Compiled output (generated)
docker/            (reserved for ancillary assets)
```

## Design notes

- **Routing**: `net/http.ServeMux` only. The handlers package exposes
  `Routes(mux)` and registers every URL the spec requires.
- **Persistence**: `modernc.org/sqlite`, a pure-Go SQLite driver. CGO is
  disabled in the build, so the binary is fully static and runs on
  `scratch`.
- **History trim**: enforced in `RecordCheck` — we keep only the 10 most
  recent rows per monitor, so the table can never grow unboundedly.
- **Frontend**: Tailwind compiled with the standalone CLI inside the
  Docker build. The runtime image has no Node, no npm, and no source CSS.
- **Status rules**: a monitor is **UP** when the response status is in
  `[200, 400)`; otherwise **DOWN**. Latency and error details are never
  exposed in the UI, by design.
- **Auto refresh**: a 10-line inline script reloads the dashboard every
  10 seconds so the status pills and history strip stay fresh.

## License

MIT.
