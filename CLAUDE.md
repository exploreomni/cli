# omni-cli

Go CLI for the Omni API. All commands are auto-generated from the OpenAPI 3.1 spec at build time — no hand-written endpoint wrappers needed.

## Architecture

The CLI embeds the OpenAPI spec (`api/openapi.json`) into the binary. At startup, it parses the spec with `libopenapi` and generates cobra subcommands for every operation. Each API tag becomes a command group, path params become positional args, query params become flags, and request bodies are passed via `--body` flag or stdin.

## Project Structure

```
cmd/omni/                  # Entry point + hand-written commands
  main.go                  # Root cobra command, spec loading, global flags
  config_commands.go       # config init/show/use (hand-written)
  agent_help.go            # omni agent-help — AI agents should run this first to learn the CLI
  chat_command.go          # omni chat — conversation with Omni AI (hand-written)
  output.go                # Response formatting
  openapi.json             # Embedded copy of spec (copied by Makefile)
internal/
  openapi/generate.go      # OpenAPI spec → cobra commands
  auth/auth.go             # Authenticated HTTP requests
  chat/                    # omni chat: API client, session, markdown rendering, TUI, line mode
  config/config.go         # Profile management, config resolution
  output/output.go         # JSON output helpers
api/
  openapi.json             # Source of truth OpenAPI spec
Makefile
```

## Development

```bash
make build                 # Build the binary
make sync-spec             # Update spec from monorepo
make test                  # Run tests
./omni --help              # See all commands
./omni models list --help  # See flags for a specific command
```

## Adding API Endpoints

You don't. Just update `api/openapi.json` (run `make sync-spec`) and rebuild. New endpoints appear as CLI commands automatically.

## Auth

API token is resolved with this precedence (highest wins):
1. `--token` flag
2. `OMNI_API_TOKEN` env var
3. Profile's `apiKey` from config file

Base URL is resolved with this precedence (highest wins):
1. `--base-url` flag
2. `OMNI_BASE_URL` env var
3. Profile's `apiEndpoint` from config file

The CLI refuses to send tokens over non-HTTPS or to unrecognized domains. Set `OMNI_CLI_DANGEROUSLY_ALLOW_INSECURE_REQUESTS=1` to bypass (e.g., local dev).

Config directory is resolved as: `OMNI_CONFIG_DIR` > `XDG_CONFIG_HOME/omni-cli` > `~/.config/omni-cli` (macOS/Linux) or `%AppData%/omni-cli` (Windows). The config file is `config.json` within that directory. Override the full path with `OMNI_CONFIG_PATH`.

## Output

All output is JSON to stdout. Errors go to stderr as JSON. Use `--compact` for non-indented output (good for piping to `jq`).

Nothing is written to stdout on failure: HTTP ≥400 bodies, error messages, and subcommand suggestions all go to stderr, and the exit code is non-zero. There are two exceptions, both still exiting non-zero: a multi-job query stream where some jobs succeeded renders the results that did decode and reports the failed jobs on stderr; and `config login`/`config init` with JSON output leave the device-code line on stdout when the login then fails, since it's written before the outcome is known — the exit code decides, not stdout. A failed API call leaves exactly one JSON document on stderr — `{"error": <detail>, "status": <code>, "body": <the API's payload>}` — so `2>err.json` stays parseable; nothing else is printed alongside it. `config login` and `config init` with JSON explicitly chosen (`jsonOutputChosen`) report any runtime error the same way (`loginRunE`), but stderr may already hold the device prompt or a fallback note, so the contract there is that the *last* stderr line is a compact `{"error": …}` envelope (`"status": 403` for an IP-allowlist block); other hand-written commands still print cobra's plain `Error:` line. Runtime errors don't print the usage block (flag-parse errors still do).

`query run` and `query wait` stream NDJSON with rows as base64 Arrow. For `--format human` and `--chart` the CLI decodes that stream (`internal/result`) and renders from the model's field metadata in `summary.fields` — label, `is_dimension`, `data_type`, `format` — polling `query/wait` until every job finishes. Nothing is inferred from names or values. `--chart` (on API command groups only, with `--chart-value`, `--chart-rows`) draws the Omni app's bar table: every dimension a column, every measure a column of bars scaled to its own maximum; `--chart-value` narrows the bars to the measures it names, in that order (on a pivot, the measures spread across the pivot values). A query whose `model_job.pivots` names result columns is reshaped from the stream's long-form rows (`Set.Pivot`) for both the table and the chart — the other dimensions as rows, a column per pivot value and measure (pivot value over measure label), pivot values in the order the stream's row groups agree on, falling back to the pivot fields' own sort (descending if the query sorts them so), capped at `column_limit` — and a measure's bars share one scale across its pivot columns; a chart drops columns that don't fit the terminal, with a note (a table shows every column up to `column_limit`). It is accepted only on commands whose spec returns the stream (`query run`, `query wait`) and refused before any request otherwise; a `resultType` in the body is dropped (with a note in human mode) since those documents carry no metadata; an explicitly requested JSON format (`--format json`, `OMNI_OUTPUT_FORMAT`, or the profile's `defaultOutputFormat`) is an error, while the JSON a pipe auto-resolves to is not, so `--chart | less` draws. `--workbook` (same groups) sets `workbookUrl: true` on a body whose spec declares it — refused with `planOnly`, and refused rather than silently dropped when there is no JSON object to set it on — and surfaces the `X-Omni-Workbook-Url` header: a line under human-rendered output, or on stderr (plain for a passed-through CSV/XLSX, `{"workbookUrl": …}` in JSON mode) so stdout stays the payload. Human rendering strips control characters from API and warehouse text (cell values, labels, JSON strings and keys, error details, the workbook link) so a value can't drive the terminal; JSON output and passed-through payloads are untouched. Stream rendering is buffered and written once, and a failing `query/wait` poll reports through the same error envelope as any API call.

A 2xx body that isn't JSON (e.g. `query run`'s `text/ndjson` stream, or CSV/XLSX when `query run`'s body sets `"resultType"`) is passed through to stdout unchanged and counts as success. The body is read in full before anything is written, so a truncated response never leaves a partial payload on stdout.

A successful `config init` or `config login` at a terminal ends with a welcome banner for the profile just connected (`internal/output/banner.go`: Blobby, the version, the profile's instance and auth method, the working directory). The gate in `cmd/omni/banner.go` is `interactiveHumanOutput` (shared with the update notice: stdout and stderr both TTYs, human output format) plus `bannerOptedOut` (none of `CI`, `TERM=dumb`, `OMNI_NO_BANNER`, or a coding agent's marker variable such as `CLAUDECODE` or `AI_AGENT`) — so agents and scripts never see it, and no other command prints it. The instance field is the endpoint's host alone (`endpointHost`): an endpoint is saved as typed, so its userinfo, path and query never reach the screen. The banner is drawn to the terminal's width (the sky is cropped below 103 columns; under 72 there is no banner) and reads only the saved config: no network, no secrets.

## Chat

`omni chat` (`cmd/omni/chat_command.go`, `internal/chat`) is a hand-written, interactive command over the AI job endpoints: submit a prompt (`POST /api/v1/ai/jobs`), poll the job's status every 2s, then fetch its result. A status request that fails with a network error or a 5xx is retried on the next poll, up to five in a row, since the job is still running; a 408 or 429 counts the same, and any other 4xx ends the wait. A job has no time limit, so the wait is bounded by signs of life: when the status (state, `updatedAt`, `progress`) has not changed for `stallTimeout` (10 minutes), the chat stops waiting and cancels the job. It is not JSON-in, JSON-out: `--format` and `--compact` have no effect on it.

`Session` (`session.go`) holds the conversation and runs the slash commands; `Client` (`client.go`) is the typed API client and re-resolves the token once after a 401, so a session that outlives its OAuth access token keeps working. Two front ends sit on top of them. With stdin and stdout both terminals, `RunTUI` (`tui*.go`) is a full-screen Bubble Tea v2 program: it runs on the alternate screen so the input stays pinned under a scrolling viewport, and reports the mouse (`MouseModeCellMotion`) so the wheel scrolls the conversation while Up and Down recall input history. Without mouse reporting a terminal sends the wheel as arrow keys on the alternate screen, which cannot be told apart from the keys. Otherwise `Lines` (`linemode.go`) reads one message per line, writes answers and command output to stdout and progress, notes and errors to stderr, and returns `ErrAskFailed` (exit 1) if any question went unanswered. It never prompts, since the next line of input is the next message: a question with no model fails pointing at `-m`, a bare `/model` or `/resume` prints its list, and `--resume` without an ID is refused.

The slash commands are listed once, in `Commands` (`session.go`): the `/help` text is built from it, and the full-screen chat's command menu (`tui_menu.go`) filters it while the input is a lone `/word`.

`TestChatEndpointsExistInSpec` (`cmd/omni/chat_command_test.go`) pins the hand-written paths to the embedded spec.

The remembered model, topic and branch live per profile in `chat.json` in the config directory, and input history in `chat_history` beside it. `/topic` and `/branch` set only what the model has: the front ends check the name against the model's topics (`GET /api/v1/models/{modelId}/topic`) or its active branches (`GET /api/v1/models?modelId=…&include=activeBranches`) and store the topic's name or the branch's model-level ID; a change of model clears both. Every string from the API is sanitized before it is drawn, in both front ends. Answers are rendered by the in-repo markdown renderer (`markdown.go`); result rows use `output.RowsTable`.

Bubble Tea is v2 (`charm.land/bubbletea/v2`) while `internal/output` uses lipgloss v1. Bubble Tea v1 must not be imported anywhere in the binary: its package `init` queries the terminal's background colour, which would write escape sequences on every `omni` command at a terminal and stall for seconds where the terminal doesn't answer.

A group command with no subcommand (`omni models`) prints its help to stderr and exits 1; an unknown subcommand errors with suggestions, `--help` or not (`omni models list-branches --help` is a typo, not a help request).
