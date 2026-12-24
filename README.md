# q0

Search UTF-8 files, inspect unfamiliar logs, and run SQLite queries directly on the original files. Use `q0` in a terminal or as a local [MCP](#mcp) server. No database import, background service, or model account is required.

## Install

### Homebrew on macOS or Linux

Use both commands on the first installation. The formula lives in this repository.

```sh
brew tap cahlchang/q0 https://github.com/cahlchang/q0.git
brew install cahlchang/q0/q0
```

### WinGet on Windows

This project supplies its own [WinGet manifests](winget). If local manifests are disabled, an administrator must first run `winget settings --enable LocalManifestFiles`. This setting applies to all local manifests. Review the [WinGet documentation](https://learn.microsoft.com/windows/package-manager/winget/install#local-install) before enabling it.

In PowerShell, download the manifests and install from the extracted directory.

```powershell
Invoke-WebRequest https://github.com/cahlchang/q0/releases/latest/download/q0-winget.zip -OutFile .\q0-winget.zip
Expand-Archive .\q0-winget.zip -DestinationPath .\q0-winget
winget install --manifest .\q0-winget
```

### Portable archives

Download the matching [release archive](https://github.com/cahlchang/q0/releases/latest), verify its SHA-256 against `SHA256SUMS` and extract the entire archive. Keep `q0-runtime` beside the executable. Use `q0 version` to check the installation. On Windows, use `.\q0.exe` if the directory is outside `PATH`.

## Built-in local model

Search, SQL, automatic delimiter detection and change counts work offline. Only model features use weights. The first model request downloads [Qwen3 0.6B Q8_0](https://huggingface.co/Qwen/Qwen3-0.6B-GGUF) once (639,446,688 bytes), checks its pinned SHA-256 and runs the bundled CPU engine locally. The download contains no log data. Inference needs no server or account. A failed local request returns an error. No cloud provider is contacted for inference unless explicitly selected.

```sh
q0 model status
q0 model fetch
q0 model use /absolute/path/to/another-instruct-model.gguf
q0 model use default
```

`status` shows the current path without downloading anything. `fetch` is optional for offline preparation. `use` tests a trusted local GGUF before saving the selection. Keep the file in place. Models need a chat template and architecture supported by the bundled [llama.cpp build](https://github.com/ggml-org/llama.cpp/releases/tag/b13000). A successful probe verifies loading and constrained generation, not task accuracy. A new model gets its own summary cache. Already verified layouts remain reusable.

The CLI and MCP share this per-user selection. Set `Q0_MODEL_HOME` to an absolute directory to isolate the selection and weights. Use `-provider off` to disable model requests.

## Try it

Save the following three lines as `app.log` in the current directory.

```jsonl
{"level":"INFO","msg":"started","service":"web"}
{"level":"ERROR","msg":"timeout","service":"api"}
{"level":"WARN","msg":"retry","service":"api"}
```

```sh
q0 inspect -quick app.log
q0 -i 'error|warn' app.log
q0 -r 2:3 app.log
q0 query -sql "SELECT fields->>'service' AS service, count(*) FROM logs GROUP BY 1 ORDER BY 1" app.log
```

The last command prints two rows, `"api"` with 2 and `"web"` with 1. Run `q0 inspect app.log` to count lines by log level. The next inspection can reuse unchanged counts.

## Output in v2

CLI and MCP responses use short text by default. SQL values appear in SELECT order, separated by tabs. Strings are quoted, SQL NULL is `null`, and blobs use `base64(…)`. Empty results say `no rows`. Check for `truncated` and `checkpoint_committed=false` before relying on the result.

For scripts that read the v1 JSON format, use `q0 query -full`, `q0 inspect -full` or `q0 -full` for searches. MCP accepts `full: true` on either tool. Start the server with `q0 mcp -root DIR -full` to use JSON across all requests.

## Start with counts

`q0 watch app.log` runs one local SQL aggregation and exits. Run it again to check for new complete lines.

```text
initial 80 lines errors 1 last=15 warnings 1 last=76
unchanged
appended 1 line errors 1 last=81 partial_line_pending
```

Use `q0 -r 78:84 app.log` to check the context around line 81. Errors and warnings require an explicit level. Investigate `issues` (parse problems) and `hints?` (possible events found by text) separately. A missing count cannot establish that an application is healthy. Use SQL for application-specific checks or for a complete list of matches.

The first check starts at the beginning. A final line without a newline waits for completion. A changed prefix, file replacement or parser change triggers a fresh count marked `reset`. Use `q0 watch -again app.log` to count again from the beginning. A truncated watch fails without moving its checkpoint.

## Reuse delivered lines

```sh
q0 -session demo -r 1:30 app.log
q0 -session demo -r 21:40 app.log
q0 -session demo -again -r 1:30 app.log
```

If all 40 lines exist, the second command returns `seen 21-30` and lines 31–40. The third returns the original range. Ranges, regular expressions, literal searches, exact filters and source definitions share coverage. Counts, SQL results, unverified candidates, `-changes` and `-full` bypass this omission.

Use a different session per conversation. The CLI takes `-session`, then `Q0_SESSION`, then `CODEX_THREAD_ID`. Without a session the CLI returns repeated lines as usual. MCP uses a fresh scope per server process when none is configured. A shared server should receive an explicit `session` from each conversation. Use the same root, state directory and session to share progress across clients. Watch and incremental checkpoints are also scoped by session.

`seen` records output, not a review decision. Use `-again` or `again: true` after context loss, client truncation or when verifying evidence. The CLI records a successful write. MCP records a prepared response and cannot confirm client receipt. A truncated result records no new ranges. Full content hashes protect against same-size rewrites. This costs local I/O even on a hit. Up to 128 disjoint intervals per file are tracked. Excess history can lead to repeated output. q0 stores fingerprints and coordinates, without a copy of the source.

## Focus on a definition

```sh
q0 source score train.py utils.py
q0 source Type.Method file.go
q0 source -again score train.py utils.py
```

q0 returns a definition and the direct references it can resolve in the files you supply. The Go parser is built in. Python needs a local Python 3.8+ interpreter (`python.exe` on Windows, `python3` elsewhere). It parses UTF-8 source in isolated mode without running that source. Supply one language at a time. Narrow ambiguous names. Dynamic calls, transitive dependencies and files outside your selection may need separate checks.

The default body budget is 240 lines and 24 KiB. Increase `-max-rows` or `-max-bytes` if you see `truncated`. Each definition appears whole or has an explicit status. When the selection is unchanged and fully covered, q0 can skip parsing it again.

## Search

Use relative file names under `-root` (the current directory by default). Quote globs to let q0 expand them. Place options before the pattern and paths.

| Command | Result |
| --- | --- |
| `q0 timeout app.log` | Lines matching a Go regular expression |
| `q0 -F '[worker]' '*.log'` | Literal matches across files |
| `q0 -i -c error app.log` | Count case-insensitive matches |
| `q0 -r 10:15 app.log` | Lines 10 through 15, inclusive |
| `q0 -- '-retry' app.log` | A pattern beginning with a dash |

Search results show `line:text`, grouped by file for multiple paths and globs. Counts print as a number. With `-full` each match is a JSON array and incremental or truncated results use an object.

## Query

Use one read-only SQLite `SELECT` against the virtual table `logs`. Each physical line is one row. q0 detects JSON Lines, logfmt, CSV and TSV with headers, and plain text. Multiline records are outside its scope. If the format is unusual, pass `-pattern` with named Go regexp captures to `inspect` or `query`.

| Columns | Meaning |
| --- | --- |
| `file`, `line`, `offset` | Relative path, one-based line number, zero-based byte offset |
| `text`, `message` | Original line and extracted message |
| `level`, `ts` | Normalized severity and timestamp when recognized |
| `fields` | Parsed fields as JSON, accessible with SQLite JSON operators |
| `format`, `issue` | Detected format and any parsing issue. A CSV or TSV header has `issue='header'`. |

```sh
q0 query -sql "SELECT level, count(*) FROM logs GROUP BY level" '*.log'
q0 query -sql "SELECT file,line,message FROM logs WHERE level='ERROR'" app.log
q0 query -pattern '^(?P<level>[A-Z]+) (?P<msg>.*)$' -sql "SELECT level,message FROM logs" worker.log
```

By default, q0 returns up to 40 rows and 16,384 bytes of row data measured as JSON. If `truncated` appears, narrow the selection, aggregate, or raise `-max-rows` and `-max-bytes`. A query may still scan the entire input.

## Filter with words

Use `-filter` in place of `-sql`. A complete explicit condition runs locally without a model.

```sh
q0 query -filter 'contains "timeout"' app.log
q0 query -filter 'excludes "retry"' app.log
q0 query -filter 'level=ERROR' app.log
q0 query -filter 'ERRORレベルで「timeout」を含む行' app.log
q0 query -filter '「timeout」を含み、「retry」を含まない行' app.log
```

Literal tests match the exact case anywhere in the raw line, including negated messages. A severity filter requires one recognized top-level severity field or a leading level token such as `[ERROR]`, optionally after a timestamp. It skips conflicting or ambiguous evidence. Ordinary SQL `level` and inspection counts can also use words inside messages. Use explicit conditions or SQL for incremental checks.

For other wording, the embedded model suggests up to three English search terms from the query alone. q0 uses fixed, ASCII case-insensitive substring tests joined by OR. No log lines enter this prompt. The local state caches terms by model and query digest. The first use may download weights. Use `-provider off` to reject requests that need suggestions.

```sh
q0 query -filter 'network problems' app.log
q0 query -filter 'network problems' -review app.log
```

The first command reports unverified terms and a candidate count. The second previews candidates marked `?`. Suggestions can include irrelevant rows and miss relevant ones, even when the count is zero. Verify the intended condition against the source. To repeat a check, supply an explicit condition or SQL. Suggestions never advance a checkpoint, run generated SQL or become confirmed results. With `-full` they stay under `filter.pending` with `filter.candidate_count` or `filter.candidates`, separate from `rows`.

## Learn a parser

q0 automatically recognizes some pipe, semicolon and tab layouts with severity labels. This runs locally. For example, save the following lines as `events.pipe`.

```text
INFO|web|started
ERROR|api|timeout
WARN|api|retry
```

```sh
q0 inspect events.pipe
q0 query -sql "SELECT fields->>'field1', message FROM logs WHERE level='ERROR'" events.pipe
```

The result contains `"api"` and `"timeout"`. The generated layout is `{level}|{field1}|{msg}`. Check `parser.template` with `-full` and spot-check extracted values before relying on their meaning.

For an unfamiliar layout, `-infer` on `inspect` or `query` lets the model propose a template. The model runs only when built-in and verified parsers cannot handle the file.

```sh
q0 inspect -infer worker.log
q0 query -sql "SELECT line,fields FROM logs WHERE issue IS NULL" worker.log
```

q0 samples up to 24 lines across the file, reserving every third sample for validation. At least three eligible lines are required. Up to six masked examples go to the model. Words and digits are replaced, while delimiters and severity names can remain visible. The provider only proposes a template. Go quotes separators, compiles an anchored expression and checks at least 90% coverage on each of the training and held-out sets. This checks structure, not semantic correctness.

Verified templates persist in local state. Another file with the same extension must pass validation before reusing a suggested template. Find unmatched lines with `WHERE issue='no match'`. If `parser.needs_review` appears after an append, inspect those lines and use `-infer` to reassess the layout or `-pattern` to supply your own. Inference cannot be combined with `-quick` or `-pattern`.

## Summarize changes

```sh
q0 inspect -delta app.log
q0 inspect -delta -summary app.log
q0 inspect -delta -summary -detail app.log
```

The first call records a baseline of complete lines. After appending, choose one command. The default gives counts. With `-summary` the embedded model selects a short follow-up in Japanese. Add `-detail` for file diagnostics, available fields, line ranges and the full summary. All three use the same checkpoint. Use `-full` for `brief` and `files[].delta` as JSON. An unfinished final line waits for a newline.

| `delta.status` | Meaning |
| --- | --- |
| `initial` | All complete lines on first use |
| `appended` | Newly completed lines |
| `unchanged` | No new complete lines. No summary request is made. |
| `reset` | The source or parser changed. Counts are signed differences after a fresh scan. |

Delta summaries send only grouped counts and change categories. A failed read or summary leaves the delta checkpoint unchanged. Full inspections and SQL queries have independent checkpoints. An ordinary `inspect` also reports appended counts when it can extend an earlier complete scan.

## Follow changes

```sh
q0 query -changes -sql "SELECT line,message FROM logs WHERE level='ERROR'" app.log
```

Repeat the same command after appending lines. The first run includes all newline-terminated lines. Subsequent runs pick up new complete lines for that file, parser, and SQL. A trailing partial line waits for a newline. Check `checkpoint_committed` before relying on the next run. Truncated results or a query that stops before the end can leave the checkpoint unchanged.

Watch, read tracking and session-scoped incremental reads check full content hashes. Other modes normally use file identity, size, modification time and sampled content. For files that may be rewritten in place, use `-strict` consistently to verify the full prefix. This adds disk I/O.

## MCP

Configure a stdio server with `q0` as the command. Replace the sample directory with a dedicated directory of files you intend the client to read.

```json
{
  "mcpServers": {
    "q0": {
      "command": "q0",
      "args": ["mcp", "-root", "/path/to/logs", "-provider", "embedded"]
    }
  }
}
```

On Windows, a path such as `C:/logs` works. Use an absolute executable path if the client cannot find `q0`.

- `log_inspect` accepts `{"paths":["app.log"],"quick":true}`. Omit `quick` to compute counts.
- Start with `log_query` and `{"paths":["app.log"],"watch":true}`. Inspect selected lines with `{"paths":["app.log"],"lines":"78:84"}` or a definition with `{"paths":["train.py","utils.py"],"symbol":"score"}`. Add `again: true` to replay a selection or restart a watch. Both tools accept `session`.
- For a change report use `{"paths":["app.log"],"delta":true}` with `log_inspect`. Add `summary: true` to request a model summary. Neither option works with `quick`.
- Both tools accept `infer: true`. With `embedded` the client can trigger the one-time model download. Use `off` for a strictly model-free server.
- `log_query` accepts `{"paths":["app.log"],"sql":"SELECT level,count(*) FROM logs GROUP BY level"}`. Optional fields include `changes`, `pattern`, `max_rows` and `max_bytes`.
- `log_query` also accepts `{"paths":["app.log"],"filter":"level=ERROR"}` or `{"paths":["app.log"],"filter":"network problems","review":true}`. See [Filter with words](#filter-with-words) for the distinction between exact matches and candidates.
- `log_inspect` accepts `{"paths":["app.log"],"delta":true,"summary":true,"detail":true}` for a detailed change report. Omit `detail` for a short response. Both tools accept `full: true` for JSON.

The client can request raw text from files under the selected root. Keep secrets outside it. Treat log contents as untrusted data. A connected client may pass results to its own model.

## Local state and optional summaries

q0 keeps metadata in `.logsql/state.sqlite3` under the root by default. Set `-state` to a private, trusted directory for read-only or shared input folders. State includes format hints, field names, fingerprints, counts, checkpoints, and any generated summaries. Repeated scans of files of at least 1 MiB can maintain up to 256 line offsets per file. Unused records expire after 30 days by default, configurable with `-ttl-days`. Keep this directory out of version control.

The default `embedded` provider keeps exact counts in Go. The model selects a follow-up check from suggestions grounded in those counts. To use a separate local chat completions server instead, substitute its model name and loopback address.

```sh
q0 inspect -summary -provider local -model my-model -endpoint http://127.0.0.1:1234/v1 app.log
```

For local authentication, set `LOGSQL_LOCAL_TOKEN` if needed. To use Anthropic, set `ANTHROPIC_API_KEY` in the environment and run `q0 inspect -summary -provider haiku app.log`. You can specify a Haiku model with `-model`. This sends data to Anthropic and may incur charges.

The summary prompt contains format labels, counts, and a masked structural sample. It excludes file paths, field names, SQL, and raw log lines. Identical prompts can reuse a cached response. For MCP, enabling a provider allows clients to request summaries through `log_inspect` with `summary: true`.

## Build and license

Use Go 1.26 or newer and run `go test ./...`. A plain `go build -o q0 .` builds the CLI without the runtime folder. To package all six targets, run `python release.py` with Python 3.10 or newer. It downloads pinned runtime archives, checks their hashes, builds with CGO disabled, and regenerates `Formula/q0.rb`, `winget/` and the assets in `dist/`.

q0 is distributed under the [MIT license](LICENSE). See [third-party notices](THIRD_PARTY.txt) for dependencies. Windows archives also include the OpenMP notice. The separately downloaded [model weights](https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/blob/main/LICENSE) use Apache 2.0.
