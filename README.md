# scheff-intake

The inbound gateway for [Scheff of Staff](https://github.com/scheff-of-staff/scheff-of-staff):
it reads mail from a transport (Gmail, read-only: the only transport today), routes each message
through one dispatch table (label → handler), and hands it to the
package that owns that job. Intake routes; it does not interpret.

| Label (default) | Handler | Delivered to |
|---|---|---|
| `Scheff/Capture` | `capture` | the orchestrator's capture webhook |
| `Scheff/Research` | `research` | the orchestrator's research-create webhook |
| `Scheff/Reading` | `newsletter` | scheff-reader's newsletter endpoint (allowlist + story extraction live there) |

**What works.** Message model, dispatch table, processed-message
record, poller with at-least-once delivery and adopt mode, single-flight
runner, API, the three handlers, the read-only Gmail transport and the
consent command. Scheff of Staff uses it for all mail intake.

**Gmail only, for now.** Gmail is the one transport. Transports sit
behind a small interface (list messages, fetch one), so another provider
means one new transport; the routing table and handlers don't change.
An IMAP transport, which would cover most providers, is on the
[roadmap](https://github.com/scheff-of-staff/scheff-of-staff/blob/main/docs/roadmap.md#mail-beyond-gmail).

## How a poll works

For each route, list the transport's messages carrying the label within
the route's window. Each message not yet handled on that route is fetched
once and given to the route's handler; it is recorded only after the
handler succeeds, so a failed delivery is retried on the next poll
(at-least-once). A message the destination can never accept (it answers
4xx, or the message is empty) is recorded as `rejected` and not retried;
the poll's errors name it. At most 50 messages are handled per poll.

**Adopt** records messages in the windows as handled without
delivering them: `?adopt=1` for every route, or `?adopt=capture,research`
for those handlers' routes only (the rest are delivered as usual). Run it
once when intake takes over a mailbox from another reader, so mail
already handled there isn't delivered again. A route whose destination
dedupes on its own (scheff-reader keeps a record of newsletter ids) is
better left out: then nothing that arrived just before the takeover is
lost.

Intake never schedules itself: an orchestrator calls `POST /api/v1/poll`
on its schedule (every 5 minutes in a Scheff deployment).

## API

Every route but `/healthz` needs `Authorization: Bearer <INTAKE_API_TOKEN>`.

| Request | Answer |
|---|---|
| `POST /api/v1/poll` | `202 {"status":"started"}`, or `409 {"status":"running"}` |
| `POST /api/v1/poll?adopt=1` or `?adopt=capture,research` | `202 {"status":"adopting"}` |
| `GET /api/v1/status` | `running`, `last` (totals, `by_route` counts per label, errors), `last_adopt` (handlers), `last_finished`, `seen` |
| `GET /healthz` | `ok` |

## Handlers

Each handler posts JSON to one destination. A 2xx is delivered; a 4xx
(other than 408 and 429) is a rejection; anything else, or a network
error, is retried on the next poll. Redirects are refused, and response
bodies are never read into errors or logs.

- **`capture`** posts `{text, source: "capture-email", source_email_id}`
  with `X-Scheff-Token` to the capture webhook. The text is the sender
  and subject (200 characters each) and the transport's snippet (1800),
  never the body. An empty message is rejected.
- **`research`** posts `{title, request, level, budget_usd, seeds,
  validate, source: "email", source_email_id, source_email_from}` with `X-Scheff-Token` to the research-create webhook. The
  subject is the title; a `[brief]`, `[standard]` or `[deep]` tag sets
  the level; a `budget: $5` line overrides the level's default (1, 3,
  8 USD) when 0 < n ≤ 100; `validate: no` turns validation off; up to 20
  URLs become seeds; the rest of the body (4000 characters) is the
  request. The source fields let the project record that it came from
  this email.
- **`newsletter`** posts `{id, from, subject, text_plain, text_html}`
  with `Authorization: Bearer` to scheff-reader, which owns the
  allowlist, the story extraction and its own record of seen ids.

The capture and research parsing is ported from the n8n workflows they
replace (`capture_email`, `research_intake`). `make parity` runs those
workflows' own JavaScript over synthetic messages
(`internal/handler/testdata/parity`, needs node and a scheffofstaff
checkout); the committed goldens are what the Go handlers are tested
against, CRLF bodies included.

## Gmail access (one time)

Intake has its own OAuth client, separate from anything else reading
the mailbox, with a single scope: `gmail.readonly`.

1. Google Cloud Console → APIs & Services: enable the Gmail API; create
   an OAuth client ID of type **Desktop app**; download its JSON. On the
   consent screen add only `…/auth/gmail.readonly`. (While the app is in
   "Testing", Google expires refresh tokens after 7 days; publish it to
   "In production" for a lasting token. Being unverified then only means
   a warning screen during your own consent.)
2. On a machine with a browser, with Docker (no Go needed):

   ```
   docker run --rm -it -p 127.0.0.1:8765:8765 \
     -v ~/Downloads/client_secret_….json:/client.json:ro \
     ghcr.io/scheff-of-staff/scheff-intake:0.2.0 auth -client /client.json -listen 0.0.0.0:8765
   ```

   Or, in this repo with Go installed: `make auth CLIENT=~/Downloads/client_secret_….json`.
   Open the printed URL, sign in **as the mailbox you're connecting**, allow. Intake listens on 127.0.0.1 for
   Google's redirect (PKCE and a random state guard it), exchanges the
   code, refuses any grant broader than `gmail.readonly`, does one test
   read, and prints the refresh token on stdout (nothing else goes
   there).
3. Store the token as `INTAKE_GMAIL_REFRESH_TOKEN` in your secret store,
   with the client id and secret. Delete the downloaded JSON or keep it
   outside any repo.

If Google later answers `invalid_grant` (revoked, expired, password
change), polls fail with a message saying so: run auth again for that
mailbox.

## Several mailboxes

Intake can read any number of Gmail mailboxes ("sources"), each with its
own routes, sharing one OAuth client. Without a sources file it reads one
mailbox, configured as above; that is the source named `default`.

1. **Connect each mailbox once** with the auth step above, signing in as
   that mailbox. The same OAuth client serves all of them; only the
   refresh token differs. (While the client is in "Testing", add each
   mailbox as a test user, or publish it.)
2. **Describe the sources** in a JSON file
   ([sources.example.json](sources.example.json)) and point
   `INTAKE_SOURCES_FILE` at it. Secrets never go in the file: each source
   names the environment variable holding its refresh token, which must
   start with `INTAKE_`. With the Scheff of Staff hub, name it
   `INTAKE_<NAME>_REFRESH_TOKEN`: the only per-mailbox name its secrets
   store accepts (on the server, `make secrets-set NAME=…`).
3. **Set each source's refresh token** in that variable, and restart.

```json
{"name": "assistant", "transport": "gmail", "address": "assistant@example.org",
 "refresh_token_env": "INTAKE_ASSISTANT_GMAIL_REFRESH_TOKEN",
 "routes": [{"to": "+capture", "handler": "capture", "window": "7d"}]}
```

- **Routes by label or by address.** `{"label": "Scheff/Capture"}` works
  as before. `{"to": "+capture"}` matches mail delivered to the source's
  address with that plus-tag (`assistant+capture@example.org`), and a
  full address works too; no labels or filters needed in the mailbox.
  It matches the address in To, Cc or Delivered-To, so mail sent to it
  directly, copied to it, forwarded to it, or sent by the mailbox to
  itself (which Gmail never "delivers") all count.
- **A new source starts from now.** On its first poll, whatever is
  already in its windows is recorded without being delivered, so
  connecting a mailbox doesn't replay the last two weeks. Set
  `"backfill": true` on a source to deliver the window instead.
- **Keep your existing mailbox as `default`.** Naming it `default` in
  the sources file keeps its record and message ids exactly as before,
  so nothing is delivered twice. Other sources' ids are
  `<source>:<id>`, and their deliveries carry `source_mailbox`.
- **One failing source doesn't stop the others.** Its errors appear in
  the poll's errors and `/api/v1/status`, named by source.

**Mail isn't showing up?** `scheff-intake check` runs every route's
search once and prints, per mailbox and route, how many messages match
and how many of those intake hasn't handled yet: counts only, never
content or addresses, and nothing is fetched, delivered or recorded.
Run it where intake runs, with the same environment (in a Scheff
deployment, `make intake-check` on the server). `0 matching` means the
search finds nothing (wrong address or label, or the mail is older than
the window); `matching` but `0 not yet handled` means it was already
delivered, adopted or rejected.

```
default
  capture → capture            (label Scheff/Capture, 7d)  0 matching, 0 not yet handled
assistant
  assistant/capture → capture  (address route, 7d)         1 matching, 1 not yet handled
```

## Configuration

Environment only; see [config.example.env](config.example.env).

| Variable | Default | |
|---|---|---|
| `INTAKE_LISTEN` | `127.0.0.1:8447` (`:8447` in the image) | API address |
| `INTAKE_API_TOKEN` | (required) | bearer token for `/api/v1/`, 16+ characters |
| `INTAKE_STATE` | `/data/state.json` | processed-message record |
| `INTAKE_ROUTES` | capture 7d, research 14d, newsletter 14d | dispatch table (one mailbox) |
| `INTAKE_SOURCES_FILE` | | several mailboxes (replaces `INTAKE_ROUTES` and `INTAKE_GMAIL_REFRESH_TOKEN`) |
| `INTAKE_GMAIL_CLIENT_ID`, `_CLIENT_SECRET`, `_REFRESH_TOKEN` | (required) | Gmail credentials |
| `INTAKE_CAPTURE_URL`, `_TOKEN` | | capture webhook |
| `INTAKE_RESEARCH_URL`, `_TOKEN` | | research-create webhook |
| `INTAKE_NEWSLETTER_URL`, `_TOKEN` | | scheff-reader's newsletter endpoint |
| `INTAKE_POLL_TIMEOUT` | `15m` | bound on one poll |

A route whose handler has no URL stops startup, as does a missing
credential.

## Dispatch table

`INTAKE_ROUTES="Scheff/Capture=capture:7d;Scheff/Research=research:14d;Scheff/Reading=newsletter:14d"`:
`label=handler[:Nd]`, separated by `;`. Windows are 1–90 days (default 14).
Each route searches `label:<label> newer_than:<N>d`, as Gmail's search
box writes it (spaces in a label become `-`).
A message carrying two routed labels goes to both handlers. A route
naming an unknown handler stops startup.

## Security

- **Read-only transport.** Intake never sends, modifies, labels or
  deletes mail: its only Gmail calls are `messages.list` and
  `messages.get`, and a token granted any scope beyond `gmail.readonly`
  is refused, at consent and at every token refresh.
- **Credentials stay out of errors and logs**; Gmail errors carry the
  HTTP status and Google's status code only.
- **Message content is untrusted** and is never logged: logs and errors
  carry route names, message keys and counts only.
- **The processed-message record is intake's own file** (mode 0600). A
  corrupt file stops the poll rather than starting empty, which would
  re-deliver every message still in the window.
- **One token** gates the API, compared in constant time.

## Development

```
make check     # go vet + go test
make build     # bin/scheff-intake
make parity    # regenerate the handler goldens (node + a scheffofstaff checkout)
make image     # local image; make ship HOST=… streams one to a host
make release   # by hand (needs docker login ghcr.io); normally a pushed vX.Y.Z tag
```

Releases come from GitHub Actions
([`release.yml`](.github/workflows/release.yml)): bump `VERSION` in the
Makefile through a pull request, then push a matching tag
(`git tag vX.Y.Z && git push origin vX.Y.Z`). The workflow runs the
checks, refuses a tag that doesn't match the Makefile, and pushes the
version and `latest` for amd64 and arm64. `make release` still
publishes by hand after `docker login ghcr.io`.

## Checks and CI

`make check` runs `go vet` and `go test`. `make pii-scan` checks every
tracked file for personal data: copy `.pii-patterns.example` to the
gitignored `.pii-patterns` and fill in your own names, domains and
addresses (it prints file and line numbers, never the match).

CI (`.github/workflows/ci.yml`) runs on every push to `main` and every
pull request: `go vet`, `go test`, `govulncheck`, gitleaks over the
whole history, and the personal-data scan, whose patterns come from the
`PII_PATTERNS` repository secret (a fork's pull request skips that one
scan with a warning). Actions are pinned to commits and tools to exact
versions.

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
