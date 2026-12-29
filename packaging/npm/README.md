# @hai/cli

HAI Harness command-line entry (macOS arm64; Node >= 18). The npm package is a
thin wrapper: on first use it downloads `HAI-acp-<version>-macos-<arch>.zip`
(containing `hai-acp`, `hai-exec` and `hai-bridge`) from the matching GitHub
Release into `~/.hai/cli/<version>-<arch>/`, verifies it against the release
`SHA256SUMS.txt` when available, and extracts it with macOS `ditto`. Published
release assets currently exist for **macOS arm64** only.

> The ACP Registry entry (`packaging/acp/agent.json`) launches
> `npx @hai/cli acp`. The package also exposes `hai-acp` and `hai-exec` bin
> aliases; both map to the same wrapper and select their subcommand from the
> invoked name.

## Usage

```bash
npx @hai/cli acp     # ACP v1 server on stdio (also the ACP Registry launch)
npx @hai/cli exec -p "fix the failing test" --cwd . --output-format stream-json
npx @hai/cli --version
```

With no subcommand, arguments are passed to `hai acp` (so `npx @hai/cli --help`
or `npx @hai/cli --debug` reach `hai-acp`). `--version` is only treated as the
wrapper version when it is the first argument.

`hai acp` accepts `--bridge <path>` (or `HAI_BRIDGE_BIN`) and `--debug` /
`--version`; see `hai-acp` for details.

### Headless CLI (`hai exec`)

`hai exec` runs a single prompt without an interactive UI and prints either the
final answer or a machine-readable event stream. It is aimed at scripts,
orchestrators and CI.

```bash
# Plain text (final assistant answer on stdout only):
npx @hai/cli exec -p "summarize README.md" --cwd .

# NDJSON stream (schema v1): one JSON object per line, final line is `type:"result"`:
npx @hai/cli exec -p "fix the failing test" --cwd . --output-format stream-json

# Single final result object:
npx @hai/cli exec -p "list the TODOs" --cwd . --output-format json

# Resume an existing session and pick mode/model/effort:
npx @hai/cli exec -p "continue" --resume <session-id> \
  --mode full-access --model <model> --effort high
```

Flags:

| Flag | Description |
|---|---|
| `-p` / `--print <prompt>` | Prompt to run (required; a trailing positional prompt is also accepted, after flags). |
| `--output-format text\|json\|stream-json` | Output format (default `text`). stdout is protocol only; logs go to stderr. |
| `--cwd <dir>` | Workspace directory (default: current directory; must exist and be a directory). |
| `--mode hitl\|auto\|full-access` | Session permission mode (default `auto`). Validated before touching the bridge (unknown values exit `2`). |
| `--model <name>` / `--effort <level>` | Applied via `switch_model` / `switch_effort` after session creation; failures exit `2`. |
| `--resume <session-id>` | Continue an existing session in `--cwd` (checked via bridge `list`; missing session exits `2`; passed as `new_session.id`). |
| `--bridge <path>` | Explicit `hai-bridge` path (default: `HAI_BRIDGE_BIN`, next to the binary, or `PATH`). |
| `--debug` | Verbose diagnostics on stderr. |
| `--version` | Print the binary version and exit. |
| `-h` / `--help` | Print usage on stderr and exit `0`. |

Exit codes: `0` success, `1` run/bridge error, `2` usage/parameter/config
error, `130` interrupted (SIGINT/SIGTERM).

Headless behaviour without a UI:

- `tool_approval_requested` is auto-denied (`approve:false`); stderr logs
  `auto-denied approval <id> <name>`. Use `--mode auto` or `--mode full-access`
  for unattended runs that must not hit approvals.
- `ask_user_question` is answered immediately with a fixed fallback telling the
  model there is no interactive form.
- SIGINT/SIGTERM sends `interrupt` and waits briefly for `agent_end`, then exits
  `130`.

`stream-json` schema v1: every bridge session event becomes one line
`{"type":"<event_type>","session_id":"<sid>", ...event fields...}`
(`event_type` is replaced by `type`). Typed events include `agent_start`,
`agent_end`, `content_chunk`, `reasoning_chunk`, `tool_run_start`,
`tool_run_end`, `tool_approval_requested`, `tool_approval_resolved`,
`ask_user_question`, `command_result`, `session_run_error`,
`session_persist_error`, `session_budget_exceeded`, `compress_start`,
`compress_end`; other known session events (`llm_start` / `llm_end` /
`llm_error`, `task_*`, `hook_*`, `user_inputs_consumed`, …) are forwarded
verbatim with their original fields. The final line is:

```json
{"type":"result","subtype":"success","session_id":"…","result":"…","error":"","finish_reason":"stop","usage":{"Input":10,"Output":5},"duration_ms":1234}
```

`subtype` is `success` or `error`; `finish_reason` mirrors the bridge's
`finish_reason` (`stop`, `length`, `max_iterations`, `content_filter`, `abort`,
`error`); `usage` is `null` when the bridge reported none.

Minimal parser (Node):

```js
const { spawn } = require('node:child_process')
const readline = require('node:readline')
const child = spawn('npx', ['@hai/cli', 'exec', '-p', 'hello', '--output-format', 'stream-json'])
const rl = readline.createInterface({ input: child.stdout })
rl.on('line', (line) => {
  if (!line.trim()) return
  const ev = JSON.parse(line)
  if (ev.type === 'content_chunk') process.stdout.write(ev.content)
  if (ev.type === 'result') process.exitCode = ev.subtype === 'success' ? 0 : 1
})
```

## Environment overrides

- `HAI_CLI_BIN_DIR` — directory containing prebuilt binaries (skips the
  download; development / offline use). Needed files depend on the subcommand:
  `hai acp` requires `hai-acp` + `hai-bridge`; `hai exec` requires `hai-exec` +
  `hai-bridge`. `HAI_BRIDGE_BIN` can supply the bridge instead of a copy in this
  directory.
- `HAI_BRIDGE_BIN` — explicit path to `hai-bridge` passed to `hai-acp` /
  `hai-exec` (defaults to the downloaded / cached copy).

## Publishing

The package source lives in `packaging/npm/`. The release workflow publishes
`HAI-acp-<version>-macos-arm64.zip` with the three executables (and
`SHA256SUMS.txt`). Keep `packaging/npm/package.json`,
`packaging/acp/agent.json` and `desktop/app/package.json` versions in sync; the
release workflow checks them against the tag. To publish the npm wrapper:

```bash
cd packaging/npm && npm publish --access public
```

The ACP Registry manifest is `packaging/acp/agent.json` (with `icon.svg`).
