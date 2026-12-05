# agentd

agentd is an agent loop that runs tasks on a schedule, on an old Android phone (in Termux). Like nod, but one Go binary and one SQLite file, with only the features I use.

- Talks to me over Telegram and asks before it sends or changes anything
- Keeps notes, and todos with a deadline that it reminds me of on Telegram
- Reads Outlook and Gmail, sends from Outlook
- Works with any OpenAI-compatible provider (Chat Completions)
- Uses about 21 MB of RAM, phone setup and readings are in [ANDROID.md](ANDROID.md)

## Run

```bash
go test -tags sqlite_fts5 ./...
go build -tags sqlite_fts5 -o agentd ./cmd/agentd
./agentd serve
```

- The API listens on `127.0.0.1:8787` and prints its token once, on the first start
- `./agentd serve --no-auth` skips the token, so any app on the device can approve actions
- `./agentd backup <path>` copies the database (`~/agentd/agentd.db`)

## Config

`~/agentd/config.toml`, read at start. Only the first two are required for a run.

```toml
openai_base_url = "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"
openai_model = "qwen-plus"
task_cap_usd = 2
monthly_limit_usd = 20
telegram_chat_id = 123456789
outlook_client_id = "00000000-0000-0000-0000-000000000000"
gmail_address = "me@gmail.com"

# Only for a model without a built-in price, set both
# custom_input_usd_per_m = 0.5
# custom_output_usd_per_m = 2
```

## Secrets

Stored encrypted, and only ever sent to their `allowed_host`.

```bash
curl -X PUT http://127.0.0.1:8787/api/credentials/openai \
  -H "Authorization: Bearer $AGENTD_TOKEN" \
  -d '{"allowed_host":"dashscope-intl.aliyuncs.com","secret":"sk-..."}'
```

- `openai`: API key, host of `openai_base_url`
- `telegram`: bot token, `api.telegram.org`
- `gmail`: app password, `imap.gmail.com`
- Outlook: `POST /api/outlook/connect` returns a code and the page to enter it on

## API

- `POST /api/messages` with `{"body":"..."}` starts a run
- `GET /api/approvals` lists what waits for me
- `POST /api/approvals/{id}/decision` with `{"decision":"approve"}` or `"deny"`
- `GET /api/schedules` lists the schedules
- All other routes are in [web.go](internal/web/web.go)
