# Kiro provider

CLIProxyAPI can serve Kiro (Amazon Q Developer) accounts through the usual
OpenAI, Claude, and Responses endpoints. Requests are converted to the Kiro
`generateAssistantResponse` API and answers are streamed back in the client's
format, including tool calls and reasoning.

Supported accounts: AWS Builder ID and IAM Identity Center logins (exports that
contain `clientId` and `clientSecret`). Social (Google/GitHub) Kiro logins are
not supported.

## Import an account (headless)

Kiro has no interactive login in CLIProxyAPI. Export the account JSON from your
Kiro tooling and import it:

```bash
./cli-proxy-api --config config.yaml --kiro-import kiro-account.json
```

The file may hold one object or an array of objects with these fields:

```json
{
  "email": "user@example.com",
  "accessToken": "...",
  "refreshToken": "...",
  "clientId": "...",
  "clientSecret": "...",
  "provider": "BuilderId",
  "region": "us-east-1"
}
```

The import refreshes the token once to verify the account, then writes
`kiro-<email>.json` into `auth-dir`. A running server picks it up without a
restart. Tokens are refreshed automatically before they expire.

You can also upload an already converted auth file (`"type": "kiro"` with
snake_case keys) through `POST /v8/management/credentials`.

## Models

`GET /v1/models` lists the Kiro models, for example `claude-opus-4.8`,
`claude-sonnet-4.5`, `gpt-5.6-luna`, `kimi-k3`, `glm-5`, and `kiro-auto`
(Kiro's `auto` model). Reasoning settings (`reasoning_effort`, Claude
`thinking` / `output_config.effort`, or a `model(high)` suffix) are mapped to
the fields each model family accepts.

## Notes

- Kiro reports context usage as a percentage and does not return token counts,
  so input tokens are estimated from that percentage and output tokens from the
  response length. `/v1/messages/count_tokens` returns a local estimate.
- Kiro adds its own system prompt to every request.
- Short `ThrottlingException` bursts are treated as transient rate limits, so
  the credential is not marked as out of quota.
- Payload rules for Kiro use protocol `kiro` and apply to the final Kiro request
  body (paths start with `conversationState.`).
