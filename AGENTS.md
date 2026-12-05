# agentd

A personal assistant daemon in Go for Termux on an old Android phone. One binary, one SQLite file.
Android constraints, build and device checks: `ANDROID.md`.

One user, the phone's owner, a senior engineer. No second account.

No UI. Telegram is the remote channel. A JSON API on `127.0.0.1:8787` only covers the rest, opened by `Authorization: Bearer <token>`.

Settings live in `~/agentd/config.toml`, read once at start. An unknown key or an invalid value stops the start. Secrets never go in that file: they go in the vault through `PUT /api/credentials/{name}`.

## Check

```bash
go test -tags sqlite_fts5 ./...
go build -tags sqlite_fts5 -o agentd ./cmd/agentd
```

Without `sqlite_fts5` the schema fails to load.

## Invariants

Each has a test that fails when it breaks. Write the test from this list before the code.

1. A side-effecting tool call runs only after an approval that stores its exact arguments (`args_sha256`), once, before the approval expires.
2. Nothing retries after a side-effecting call started. A restart marks that run `interrupted`, not `failed` and not `queued`. A read-only call gets at most 1 retry.
3. Every write of a run checks the fence token in the same statement.
4. The model never sees a secret. A credential goes only to its `allowed_host` and never across a redirect.
5. Text from outside (fetched pages, HTTP responses, mail) reaches the model marked as data and never counts as an approval.
6. A run stops before a model call that would pass the task cap or the monthly limit.
7. Only the allow-listed Telegram chat ID can send a message or approve.
8. `web_fetch` and `http_request` refuse private, loopback and link-local addresses, checked on the resolved IP and on every redirect hop.

## Notes

- Mail triage is a schedule: a goal that searches and reads mail, then calls `telegram_send`. That send is side-effecting, so each fire waits 15 minutes for approval.
- Every RAM, latency or flash-wear number is a target until measured on the phone.
- Provider: OpenAI-compatible Chat Completions only (Qwen via DashScope). `tool_choice: auto` only.
