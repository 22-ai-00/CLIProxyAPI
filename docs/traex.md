# TRAE CLI (traex) provider

CLIProxyAPI can serve TRAE CLI (`traex`) accounts through the standard OpenAI
Chat Completions, OpenAI Responses, Claude Messages, and Gemini endpoints.
Requests are translated to OpenAI Chat Completions, converted to TRAE's
`/api/ide/v2/llm_raw_chat` wire format, and streamed back in the client's
format with reasoning, tool calls, multimodal images, and token usage.

## Authentication

Two authentication modes are supported:

### 1. Import an existing TRAE CLI login

If `traex` is already logged in locally, import `~/.trae/cli/auth.json` directly:

```bash
./cli-proxy-api --config config.yaml --traex-import ~/.trae/cli/auth.json
# or auto-locate ~/.trae/cli/auth.json:
./cli-proxy-api --config config.yaml --traex-import default
```

The importer accepts native TRAE CLI `auth.json` files (`{"trae": {...}}`),
single flat account objects, or arrays of account objects. It verifies each
credential live against `/api/ide/v1/get_detail_param`, caches the discovered
model catalog, and writes `traex-<user_id>.json` into `auth-dir`.

### 2. Direct Codebase Git SSH login

You can also obtain a fresh `Cloud-CLI-JWT` directly via Codebase Git SSH
(`git@code.byted.org:builtin/cli-authenticate.git`):

```bash
./cli-proxy-api --config config.yaml --traex-login
```

### Automatic token refresh

Tokens (`Cloud-CLI-JWT`) are refreshed automatically 24 hours before expiry via
Codebase Git SSH, falling back to re-reading `source_auth_path` (the imported
`~/.trae/cli/auth.json`) if SSH is unavailable.

## Models

`GET /v1/models` lists all models discovered from `/api/ide/v1/get_detail_param`
(falling back to the built-in catalog when offline), including standard (`__dev`)
and extended-context `-max` (`__max`) variants — for example:

- `seed-code-ultrafast`, `seed-code-ultrafast-max`, `seed-evolving`, `seed-2.1-pro-0915`, `seed-2.1-turbo`, `seed-code`
- `deepseek-v4.1-flash`, `deepseek-v4.1-flash-max`, `deepseek-v4-pro`, `deepseek-v4-pro-max`
- `glm-5.4`, `glm-5.4-max`, `glm-5.1`
- `gpt-6.2-astra`, `gpt-6.2-astra-max`, `gpt-6.2-sol`, `gpt-6.1-sol`, `gpt-6-astra`, `gpt-5.6-sol`, `gpt-5.6-terra`, `gpt-5.6-luna`

Reasoning settings (`reasoning_effort`, Claude `thinking`, Gemini `thinkingConfig`,
or a `model(high)` suffix) are forwarded via `reasoning_effort`.

## Notes

- Upstream queue wait heartbeats (`progress_notice`, `queue_begin`,
  `request_wait_in_queue`, `queue_end`) are transparently absorbed while waiting
  for the first token.
- TRAE's backend expects `tools[].function.parameters` as a JSON-encoded string
  and assistant history `tool_calls[]` under `function_call`; CLIProxyAPI
  converts these automatically.
- Payload rules for TRAE CLI use protocol `traex` and run once on the final
  `llm_raw_chat` request body.
- Region defaults to `CN` (`https://copilot-cn.bytedance.net`); `SG`/`I18N`
  routes to `https://copilot-sg.byteintl.net`, `US` to
  `https://copilot.byteintl.net`, and `base_url` can override the gateway host.
- `/v1/messages/count_tokens` returns a local estimate.
