# Omni CLI

Command-line tool for the Omni API. Commands are auto-generated from the OpenAPI spec at build time — no hand-written endpoint wrappers needed.

## Installation

### Homebrew (macOS / Linux) Preferred

```bash
brew tap exploreomni/tap
brew install omni
```
### Install script (macOS / Linux)

```bash
curl -fsSL https://raw.githubusercontent.com/exploreomni/cli/main/install.sh | sh
```

This downloads the latest release, verifies the SHA-256 checksum, and installs the `omni` binary to `/usr/local/bin` (or `~/.local/bin` if `/usr/local/bin` isn't writable).

If the [GitHub CLI](https://cli.github.com) (2.68+) is installed, the script also verifies the archive's [build provenance](#verifying-release-artifacts): that it was built by this repo's release workflow from that release's tag. No `gh auth login` is needed. Without `gh`, when the release has no attestation bundle, or when Sigstore can't be reached, it skips this check with a note; once the check runs, any failure stops the install. Set `OMNI_VERIFY_ATTESTATION=require` to fail instead, or `=skip` to turn it off:

```bash
curl -fsSL https://raw.githubusercontent.com/exploreomni/cli/main/install.sh | OMNI_VERIFY_ATTESTATION=require sh
```

### Download from GitHub Releases

Pre-built binaries for macOS, Linux, and Windows are available on the [Releases page](https://github.com/exploreomni/cli/releases). Download the archive for your platform, extract it, and place the `omni` binary somewhere on your `PATH`.

| Platform | Architectures |
|----------|---------------|
| macOS    | amd64, arm64  |
| Linux    | amd64, arm64  |
| Windows  | amd64         |

### Verifying release artifacts

Release archives and `checksums.txt` are signed with [GitHub Artifact Attestations](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations/using-artifact-attestations-to-establish-provenance-for-builds) (Sigstore under the hood). The install script and Homebrew formula already verify SHA-256 checksums; attestations let you additionally prove the artifact was built by this repo's `release.yml` workflow.

Verify a downloaded archive with the GitHub CLI:

```bash
gh attestation verify omni_1.2.3_linux_amd64.tar.gz --repo exploreomni/cli
```

Homebrew checks the formula's SHA-256 but not attestations (it only verifies attestations for bottles, and the formula installs the release archive). To check a Homebrew install yourself:

```bash
brew fetch exploreomni/tap/omni
gh attestation verify "$(brew --cache exploreomni/tap/omni)" --repo exploreomni/cli \
  --signer-workflow exploreomni/cli/.github/workflows/release.yml
```

### Build from source

```bash
git clone https://github.com/exploreomni/cli.git
cd cli
make build
```

The binary is written to `./bin/omni`.

### Updates

In an interactive terminal, Omni waits 24 hours after a successful check for a
newer stable release and prints an upgrade notice after a successful command.
A failed or interrupted check backs off for 15 minutes rather than retrying on
the next command, and concurrent runs coordinate through a lock file in the
cache directory, so several shells make one request between them. The check is
best-effort and is skipped in CI and whenever output isn't human-formatted on a
terminal. Set `OMNI_NO_UPDATE_NOTIFIER=1` to disable it.

To check explicitly, including from an agent or script:

```bash
omni update check --format json
```

## Quick start

### Configure a profile

```bash
omni config init
```

This creates a profile with your organization, API endpoint, and API key. You can create multiple profiles for different orgs or environments.

In an interactive terminal, a successful `omni config init` or `omni config login` ends with a welcome banner showing the profile you just connected. It never appears when output is piped or JSON-formatted, in CI, or in a coding agent's shell. Set `OMNI_NO_BANNER=1` to disable it.

### Log in with OAuth

```bash
omni config init --name prod --endpoint https://myorg.omniapp.co --auth oauth
omni config login prod        # later, to sign in again
```

OAuth login uses the device authorization grant ([RFC 8628](https://datatracker.ietf.org/doc/html/rfc8628)). The CLI prints a URL and a code to stderr:

```text
To sign in, open https://myorg.omniapp.co/oauth/device?user_code=BDKF-QRTW
and check the page shows code BDKF-QRTW
Waiting for approval (expires in 10m)…
```

Open the URL in a browser on any device and sign in to Omni; the page shows the code and the device asking for access. Check the code matches the one the CLI printed, then approve it; the CLI picks up the tokens and saves them to the profile. When stdin and stdout are a terminal and a browser can be opened, the CLI also opens the URL for you, except with JSON output (`--format json`, `OMNI_OUTPUT_FORMAT=json`, or the profile's default format), in CI, in a coding agent's shell, or over SSH. If the instance sends no usable URL with the code in it, the CLI prints the plain URL and asks you to enter the code (`and enter code BDKF-QRTW`). The code expires after 10 minutes, and Ctrl-C stops waiting.

Pass `--browser` to `config login` or `config init` to sign in through a browser on this machine instead (a localhost callback with PKCE); it opens the browser at a terminal in those cases too. The CLI also falls back to it on its own when the Omni instance doesn't offer device login, and then opens the browser on the same terms as the device code.

If login fails:

- **CLI login turned off** — the organization doesn't allow CLI login. A personal access token still works: `omni config init --auth api-key`, or set `OMNI_API_TOKEN`.
- **Login was denied** — the code was rejected in the browser. Run the login again.
- **Code expired** — nobody approved the code within 10 minutes. Run the login again.
- **HTTP 403** — the organization's IP allowlist most likely blocks this machine's IP address.

#### Headless machines, containers and agents

Device login needs no browser on the machine running the CLI, so it works over SSH, in a container, or on a CI runner: run the login there, open the URL it prints on your laptop or phone, and approve the code.

With `--format json`, the CLI also writes the URL and code to stdout as a single JSON line before it starts waiting, then blocks until the login finishes (exit code 0) or fails (non-zero, with the reason on stderr):

```json
{"verification_uri":"https://myorg.omniapp.co/oauth/device","verification_uri_complete":"https://myorg.omniapp.co/oauth/device?user_code=BDKF-QRTW","user_code":"BDKF-QRTW","expires_in":600}
```

`verification_uri_complete` is always set; when the instance sends no usable URL with the code in it, it equals `verification_uri` and the person enters the code. Nothing else goes to stdout in this mode; the success message goes to stderr. A script or coding agent can run the login in the background, read the first line, and show the person the URL and code:

```bash
omni config login prod --format json > login.json 2> login.err &
login_pid=$!
until [ -s login.json ] || ! kill -0 "$login_pid" 2>/dev/null; do sleep 0.2; done
jq -r '"Open \(.verification_uri_complete) (code \(.user_code))"' login.json
wait "$login_pid"   # returns once the code is approved, denied or expired
```

When the login fails, the exit code is non-zero and the last line on stderr is a JSON error, `{"error":"OAuth login failed: login was denied"}`, with `"status":403` when the organization's IP allowlist blocks the request. Stdout still holds the device-code line if one was written, so check the exit code, not stdout. `config init --format json` reports its errors the same way.

A server error (HTTP 5xx) while the CLI is waiting for approval ends the login; run it again.

If the Omni instance doesn't offer device login, the CLI falls back to the browser login and no JSON line is written, so a script should also watch for the process exiting, as above.

### Set your API token

Omni supports two types of API tokens:

- **Organization-wide tokens** — shared tokens scoped to an entire org
- **Personal access tokens (PATs)** — tokens tied to an individual user

Either enter your token during `config init`, or set the environment variable:

```bash
export OMNI_API_TOKEN=omni_osk_...
```

### Run a command

```bash
omni models list
omni documents list
omni --help
```

### Upload a CSV

Multipart request fields are generated as normal CLI flags. Binary OpenAPI
fields accept a local file path:

```bash
omni uploads create \
  --file ./people.csv \
  --model-id 00000000-0000-0000-0000-000000000000 \
  --view-name people
```

Multipart commands also accept `--body` JSON for compatibility. Values for
binary fields are interpreted as file paths:

```bash
omni uploads create --body '{"file":"./people.csv","modelId":"00000000-0000-0000-0000-000000000000"}'
```

### Chat with Omni AI

`omni chat` is a conversation with Omni AI in the terminal. Each message runs as an AI job against a model; the answer, the rows of the query it ran and a link to the conversation in Omni are shown when the job finishes, and follow-up messages continue the same conversation.

```bash
omni chat                         # pick a model on the first question
omni chat -m <model-id-or-name>   # ask a specific model
omni chat --resume                # pick a recent conversation to continue
omni chat --resume <conversation-id>
```

A job can run as long as it keeps reporting progress. If its status has not changed for 10 minutes, the chat stops waiting and cancels it.

The model, topic and branch are remembered per profile, so later runs start where the last one left off. A topic and a branch belong to their model: switching to a different model clears both. The profile is `--profile`, else `OMNI_CHAT_PROFILE`, else the default profile.

At a terminal the chat is full-screen:

| Key | Action |
|-----|--------|
| `Enter` | Send the message |
| `Alt+Enter`, `Ctrl+J`, or a trailing `\` | New line |
| `Up` / `Down` | Earlier and later messages |
| Mouse wheel, `PgUp` / `PgDn` | Scroll the conversation |
| `Esc`, `Ctrl+C` | Cancel the running job |
| `Ctrl+D`, or `Ctrl+C` on an empty input | Quit |

The line under the input names the profile, topic and branch, then the conversation's ID, which is a link to the conversation in Omni in terminals that support hyperlinks.

The chat takes the mouse so the wheel scrolls the conversation. To select text, hold your terminal's modifier key while dragging (often Option on macOS and Shift elsewhere); `/copy` puts a whole answer on the clipboard.

Commands inside the chat. Typing `/` lists them above the input and each further letter narrows the list: `Up` and `Down` move through it, `Tab` writes the highlighted command into the input, `Enter` runs it, and `Esc` closes the list.

| Command | Action |
|---------|--------|
| `/model [n\|id\|name]` | Pick an explorable model from a list (`/` filters it), or switch to one |
| `/topic [name]`, `/branch [name\|id]` | Scope questions to one of the model's topics or active branches; a name the model does not have is refused with the ones it has. `-` clears, and no argument shows the current one |
| `/new` | Start a new conversation, keeping the model, topic and branch |
| `/resume [n\|id]` | Pick a recent conversation, or resume one by number or ID |
| `/history` | Show the conversation again |
| `/queries`, `/csv [path]` | Show the queries the last answer ran; print or save its result rows |
| `/copy [n\|sql\|csv]` | Copy an answer, the last query as JSON, or its rows as CSV |
| `/open` | Print the conversation's link in Omni |
| `/export [path]` | Write the conversation as markdown |
| `/status`, `/cancel`, `/help`, `/exit` | Show the current scope, cancel the job, list commands, leave |

Any other `/name` is sent to Omni as a saved skill. While the command list is open, `Enter` runs the highlighted command, so a skill whose name begins a command (`/op` and `/open`) needs `Esc` before `Enter`; a name no command starts with opens no list. `/clear` and `/quit` work as other names for `/new` and `/exit`. To attach an image or PDF, drop the file onto the terminal or paste its path into a message (up to 5 files, 12 MB in total).

When input or output is piped, the chat reads one message per line and prints each answer as it arrives. Stdout carries only answers and the output of commands such as `/csv`; progress, notes and errors go to stderr. It exits non-zero if a question went unanswered:

```bash
echo "how many users signed up last week?" | omni chat -m <model-id>
```

Nothing is asked for interactively in this mode. A question with no model given or remembered fails and points at `-m`, `/model` and `/resume` without an argument print their lists, and `--resume` needs a conversation ID.

## Shell completions

`omni` supports tab completion for bash, zsh, fish, and PowerShell. Pick your shell below and run the snippet once — tab completion works on every new shell thereafter.

### zsh

Source on every shell start (simplest):

```bash
echo 'source <(omni completion zsh)' >> ~/.zshrc
```

Or install into your fpath for faster startup:

```bash
omni completion zsh > "${fpath[1]}/_omni"
# ensure `autoload -U compinit && compinit` runs in your .zshrc
```

### bash

Requires the `bash-completion` package.

```bash
echo 'source <(omni completion bash)' >> ~/.bashrc
```

System-wide install (Linux):

```bash
omni completion bash | sudo tee /etc/bash_completion.d/omni > /dev/null
```

### fish

```bash
omni completion fish > ~/.config/fish/completions/omni.fish
```

### PowerShell

```powershell
omni completion powershell | Out-String | Invoke-Expression
```

Add that line to your PowerShell profile to persist it across sessions.

After installing, restart your shell and try: `omni <TAB>`, `omni ai <TAB>`, `omni ai sea<TAB>` → `omni ai search-omni-docs`.

## How it works

The CLI embeds the OpenAPI spec (`api/openapi.json`) into the binary. At startup it parses the spec and generates cobra subcommands for every operation. Each API tag becomes a command group, path params become positional args, query params become flags, and JSON request bodies are passed via `--body` or stdin. For `multipart/form-data` bodies, top-level schema properties become flags and binary properties are read from file paths.

A request body can be given three ways: inline JSON (`--body '{"name":"x"}'`), a file
(`--body @path/to/body.json`), or stdin (`--body - < path/to/body.json`). The body is
checked as JSON before the request is sent, so a typo fails locally instead of coming
back as a generic API 400.

Endpoints whose request body is `multipart/form-data` (`uploads create`,
`uploads replace-data`) take the same `--body` forms: the JSON is a map of field
values, checked locally and then framed into form parts, with binary fields given
as file paths. Their schema fields are also exposed as flags — see
[Upload a CSV](#upload-a-csv).

Flag names are always kebab-case, whatever the spec calls the parameter (`branchId` and `branch_id` both become `--branch-id`). Spelling is forgiving: case, dashes and underscores are ignored when matching, so `--branch-id`, `--branchId`, `--branch_id` and `--branchid` all set the same flag. `--help` shows the canonical form.

A query parameter whose name would collide with a global or built-in flag (`--token`, `--base-url`, `--body`, `--schema`, ...) is registered with a `param-` prefix instead — a spec parameter named `baseUrl` becomes `--param-base-url`, so `--base-url` keeps meaning the API endpoint. `--help` notes the rename, and the value is still sent under the spec's own parameter name.

Adding a new API endpoint requires no code changes — update `api/openapi.json` (or run `make sync-spec`) and rebuild.

## Auth

Auth is resolved with this precedence (highest wins):

1. `--token` flag
2. `OMNI_API_TOKEN` env var
3. The profile's `apiKey`, or its OAuth access token for a profile set up with `--auth oauth` (see [Log in with OAuth](#log-in-with-oauth))

OAuth access tokens are refreshed automatically when they expire.

Config file lives at `~/.config/omni-cli/config.json`.

## Output

All output is JSON to stdout. Errors go to stderr as JSON. Use `--compact` for non-indented output (good for piping to `jq`).

Failures write nothing to stdout — the API's error body, the error message, and any subcommand suggestions go to stderr, and the exit code is non-zero. An empty stdout therefore means "no data", which keeps `omni ... | jq` from choking on error JSON. The exit code is the verdict, though: a failed `config login --format json` still leaves its device-code line on stdout, since that's written before the outcome is known (see [Headless machines, containers and agents](#headless-machines-containers-and-agents)).

A failed API call leaves exactly one JSON document on stderr, so `omni ... 2>err.json` stays parseable:

```json
{
  "error": "bad model id",
  "status": 400,
  "body": { "detail": "bad model id", "code": "INVALID" }
}
```

`body` holds the API's own payload and is omitted when the response wasn't JSON. A **successful** response that isn't JSON — `query run` streams `text/ndjson`, and returns CSV or XLSX with a result type — is passed through to stdout unchanged.

### Query results

`query run` and `query wait` stream results as NDJSON with the rows as Arrow. In JSON mode that stream passes through untouched. In human mode the CLI decodes it and renders what the model says about each field — its label, whether it's a dimension or a measure, and its number format — so a `NUMBER_0` measure reads `12,526` and a `percent` measure reads `39.92%`, in the query's column order. If the first response's wait window elapses, the CLI polls `query/wait` until every job has finished.

```
╭───────────────┬──────────┬────────────────────╮
│ Country       │ Sessions │ Engaged Sessions % │
├───────────────┼──────────┼────────────────────┤
│ United States │   12,526 │             39.92% │
│ Ireland       │      838 │             44.87% │
╰───────────────┴──────────┴────────────────────╯
```

### Charts

`--chart` draws the same results as the Omni app's bar table: every dimension is a column, and every measure gets a column of bars scaled to its own maximum, as the model defines them.

```bash
omni query run --body @revenue-by-category.json --chart --workbook
```

```
Category                     Total Sale Price
Jeans                            1,602,513.81 ▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇
Accessories                        955,617.30 ▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇
Outerwear & Coats                  842,064.07 ▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇
Fashion Hoodies & Sweatshir…       756,824.63 ▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇
Open in Omni: https://myorg.omniapp.co/e/1:abc123/1
```

Narrow it to some of the measures by field or label — `--chart-value engaged_sessions_percent,"Sessions"`, `events_ext.sessions` and `sessions` all work; on a pivot, only those measures spread across the pivot values, so more of them fit — and cap the row count with `--chart-rows`. `--workbook` also opens the query in an ephemeral workbook: the link prints under the output (or, in JSON mode, as `{"workbookUrl": …}` on stderr, since stdout stays the API's payload).

A query with `pivots` renders pivoted, as a table and as a chart: the remaining dimensions stay as rows, each pivot value heads its own columns, and a measure's bars share one scale across all of them. A chart drops columns that don't fit the terminal, with a note; a table shows every pivot column up to the query's `column_limit`.

```
Stage  Closed Lost                Closed Won               Negotiation
Region Total amount
AMER    $13,966,500 ████████████  $3,903,000 ███▍          $167,500 ▏
EMEA     $8,482,500 ███████▎      $1,949,500 █▋                   -
APAC     $3,919,500 ███▍          $1,591,500 █▍            $177,000 ▏
```

Values that cross zero get a zero axis rather than being scaled against the maximum:

```
Created At Month Mom Change
Feb 2024           2,793.82  │▇▇▇▇▇
Mar 2024          10,528.18  │▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇
Apr 2024             -68.70 ▇│
Nov 2024          29,857.87  │▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇▇
```

A chart is drawn from the query stream's field metadata. A `resultType` in the body would replace that stream with a document, so `--chart` drops it and says so. Flags that can't work are refused before any request is made; a `--chart-value` is matched against the result's columns once it arrives.

```console
$ omni query run --body @q.json --chart          # body sets resultType
note: --chart ignores "resultType": "csv" and reads the query stream

$ omni query run --body @q.json --chart --format json    # or OMNI_OUTPUT_FORMAT=json
Error: --chart cannot be combined with JSON output: a chart is not JSON

$ omni models list --chart
Error: --chart plots query results: use it with query run or query wait
```

Piping is fine — `omni ... --chart | less` still draws, since that JSON is auto-detected rather than asked for. Off a terminal — piped to a file, `pbcopy`, or a Slack message — the chart draws at 80 columns, which fits a code block.

| Flag | Description |
|------|-------------|
| `--chart` | Draw query results as a bar table |
| `--chart-value FIELDS` | Only these measures, by field name or label; comma-separated or repeated (default: every measure) |
| `--chart-rows N` | Most rows to draw before summarising the rest (default 50) |
| `--workbook` | Also open the query in an ephemeral workbook and print its link |

## Environment variables

| Variable | Description |
|----------|-------------|
| `OMNI_API_TOKEN` | API token for authentication |
| `OMNI_CHAT_PROFILE` | Profile `omni chat` uses when `--profile` is not given |

## Development

```bash
make build       # Build the binary
make test        # Run tests
make sync-spec   # Update spec from monorepo
make clean       # Remove built binary
```

See [CONTRIBUTING.md](CONTRIBUTING.md) to contribute. Pull requests require a signed [CLA](CLA.md).
