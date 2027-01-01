# Using the API

This page is for whoever writes a script for Sénéchal for Kiro or lets an agent set it up. Everything a person does on the page is a call, and your own server describes each one at `/api/reference`, and as an OpenAPI document at `/api/openapi.json`.

## Let an agent set everything up

1. Make an API key under **Account and security**. At first it can only look. Tick what the agent is to do, or everything, and choose the day on which the key ends. [API keys](configuration.md#api-keys) says what each right allows.
2. Copy `data/tls-public/bundle.pem` to where the agent runs. It is the server's certificate and holds no key.
3. Give the agent the API key, the address of the server and this page.

With every right ticked, the agent can change all settings, the address and the trusted proxies included. It can set the backups up and bring one back. Nobody has to press anything. It can also run any command in a tab, so keep such a key like a password, and delete it when the work is done.

## Make the first call

The certificate is made for the name `senechal-kiro.internal`, and the server answers by its number. So `curl` needs both. Put the number of your server into the first line:

```sh
SERVER=192.0.2.10
API=https://senechal-kiro.internal:9848/api
server() {
  curl -sS --cacert bundle.pem --resolve "senechal-kiro.internal:9848:$SERVER" -H "Host: $SERVER:9848" \
    -H "Content-Type: application/json" "$@"
}
```

With an API key, every call goes like this:

```sh
export KEY=senechal_kiro_...
call() { server -H "Authorization: Bearer $KEY" "$@"; }
call "$API/status" | jq .conditions
```

The answer lists what is wrong now, each with a code. An empty list means that all is well. If you have given the server a [name](configuration.md#address) and a certificate of its own, use that name in `API`, and leave out `--cacert`, `--resolve` and `Host`.

## Change a setting

Read the section, change a value and send it back with its `tag`:

```sh
call "$API/settings/terminals" > now.json
jq '{value: (.value | .max_open = 20)}' now.json |
  call -X PUT "$API/settings/terminals" -H "If-Match: \"$(jq -r .tag now.json)\"" -d @- | jq .value
```

The tag says which state you have seen. If somebody else has changed the section since, the answer is an error and nothing is saved. Read it again then.

`GET /api/settings/sections` and `GET /api/signin/sections` name all sections. A stored password or token is in no answer. Send a section without it, and it stays as it is.

## Make the first account

On the page, you do this in the browser. Without one, a command on the server and three calls do it. Define `server` as in [Make the first call](#make-the-first-call). The header `Sec-Fetch-Site` says what a browser says of the app's own page, and the calls below `/api/auth/` want it:

```sh
ask() { server -H "Sec-Fetch-Site: same-origin" -d "$2" "$API/auth/$1"; }
read -r NAME
read -rs PASSWORD
export NAME PASSWORD CODE=$(docker exec senechal-kiro senechal-kiro admin setup-token)
export TICKET=$(ask setup/password "$(jq -n '{username: env.NAME, password: env.PASSWORD, token: env.CODE}')" | jq -r .pending.ticket)
ask pending/totp/begin "$(jq -n '{ticket: env.TICKET}')" | jq -r .text
```

The name is an email address, and the password has at least 15 characters. The last line prints a secret. Enter it in your authenticator app, and send the six digits that the app shows:

```sh
read -r DIGITS
export DIGITS
ask pending/totp/finish "$(jq -n '{ticket: env.TICKET, code: env.DIGITS}')" | jq -r .signed_in.recovery_code
unset PASSWORD CODE TICKET
```

It prints the recovery code. Keep it with your password, because it lets you in when you have lost your phone.

Then make the first API key on the server. This one may do everything. Leave out what the agent is not to do. The command shows the key once:

```sh
docker exec senechal-kiro senechal-kiro admin create-key "$NAME" --label agent --right view --right screen --right tabs --right commands --right settings --right api_keys --right sign_in --right backups
```

## Which call does what

| You want to | Call |
| --- | --- |
| See what is wrong, and what each code means | `GET /api/status`, `GET /api/status/codes/all` |
| See what waits for a person | `GET /api/needs` |
| List the tabs with their names and states | `GET /api/terminals/all` |
| Open one, with a new UUID as its `id`, and close it | `POST /api/terminals`, `POST /api/terminals/{id}/close` |
| Type into one and read its screen | `GET /api/terminals/{id}/open`, a WebSocket. It speaks the [wire protocol](https://github.com/cplieger/web-terminal-engine/blob/dev/docs/wire-protocol.md) |
| See whether Kiro is installed, and try the download again | `GET /api/kiro`, `POST /api/kiro/rescan` |
| Store a picture for Kiro to look at | `POST /api/pictures/add` |
| Make a backup now, and see how it went | `POST /api/backups/make`, `GET /api/backups/attempts/{attempt}` |
| Choose the folder for the backups | `GET /api/backups/folders`, `POST /api/backups/move` |
| Bring a backup back | `GET /api/backups/runs`, `POST /api/backups/restore`. The server starts again for it |
| Say that the settings are right after that | `GET /api/settings/sections` for the tag, `POST /api/settings/confirm` |

## When a call is refused

Every refusal is JSON with a `code`, a `message` and a `remediation`, which says what to do. Go by the code, because the sentences can change. A code with a wait has `retry_after_ms`. `auth_right_required` and `right_missing` name the right that the key lacks.

## Hear of changes

`GET /api/lists/live?kind=terminals` is a stream that says when the list of tabs has changed, so you read it again only then.

## What stays the same

`GET /api/version` answers the version of the API, two numbers. The second grows when something is added. The first grows when a program written for the version before can no longer rely on the API.
