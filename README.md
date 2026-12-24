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

The last command returns `[["api",2],["web",1]]` in `rows`. To see the full counts by log level, run `q0 inspect app.log`. An unchanged file can reuse those counts on the next inspection.

## Search

Use relative file names under `-root` (the current directory by default). Quote globs to let q0 expand them. Place options before the pattern and paths.

| Command | Result |
| --- | --- |
| `q0 timeout app.log` | Lines matching a Go regular expression |
| `q0 -F '[worker]' '*.log'` | Literal matches across files |
| `q0 -i -c error app.log` | Count case-insensitive matches |
| `q0 -r 10:15 app.log` | Lines 10 through 15, inclusive |
| `q0 -- '-retry' app.log` | A pattern beginning with a dash |

Short searches print one JSON array per match with the file, line number, and text. An empty match set prints `[]`. Counts print a single array such as `[2]`. Truncated and incremental results use a JSON object with metadata. Use `q0 query` for a consistent object format.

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

By default, q0 returns up to 40 rows and 16,384 bytes of row data. If `truncated` is true, narrow the selection, aggregate, or raise `-max-rows` and `-max-bytes`. These limits apply to the output. A query may still scan the entire input.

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

The result contains `["api","timeout"]`. The generated layout is `{level}|{field1}|{msg}`. Check `parser.template` and spot-check extracted values before relying on their meaning.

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
```

The first call records a baseline of complete lines. After appending to the file, repeat the first command for local counts or run the second to ask a model for a Japanese summary of the changes. Both use the same checkpoint. `brief` contains a short local report and `files[].delta` provides structured counts. An unfinished final line waits for a newline.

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

The default change check uses file identity, size, modification time, and sampled content. For files that may be rewritten in place, use `-strict` consistently to verify the full prefix. This adds disk I/O.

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
- For a change report use `{"paths":["app.log"],"delta":true}` with `log_inspect`. Add `summary: true` to request a model summary. Neither option works with `quick`.
- Both tools accept `infer: true`. With `embedded` the client can trigger the one-time model download. Use `off` for a strictly model-free server.
- `log_query` accepts `{"paths":["app.log"],"sql":"SELECT level,count(*) FROM logs GROUP BY level"}`. Optional fields include `changes`, `pattern`, `max_rows` and `max_bytes`.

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
