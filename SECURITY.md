# Security and data handling

For a suspected vulnerability, ask for a private contact in a [GitHub issue](https://github.com/cahlchang/q0/issues) without posting sensitive details. Share the version, platform and a synthetic reproducer privately. Never attach a real log, state database, token or client configuration.

## Trust boundary

Run q0 as an unprivileged user on a trusted local filesystem. Give each trust domain its own stdio process, narrow root and private state directory. There is no network listener or per-client authentication. A session identifies read history. Every connected client can request any permitted file. Keep secrets outside the shared folder. The client can send results to its own model.

- Inputs use Go's [os.Root](https://pkg.go.dev/os#Root), relative paths and globs, regular-file and identity checks. Parent traversal, escaping links, multiple hard links, the active state directory and `.logsql` components are rejected. Avoid network shares, device trees, bind mounts and folders writable by other users. The operator chooses and secures the root, state, executable, runtime, Python interpreter and PATH.
- MCP rejects dot-prefixed names, directory links, Windows reparse points and common credential names and extensions, including private keys, credential files and state files. Globs omit restricted names. Repeat `-allow` at startup to expose a smaller set. Patterns use slash-separated, case-sensitive Go path matching. A star matches within one component. Restrictions apply to both the requested and resolved path. There is no per-call override.
- MCP rejects recognized private-key headers, Basic or Bearer authorization headers and common credential assignments in input lines, parser samples and source text. Add `-deny-content` with a Go regular expression for organization-specific markers. q0 checks the rows it reads before SQL projection. A match stops the request. These checks can miss split, encoded, unfamiliar or unscanned secrets and can reject harmless examples. Use sanitized copies. The direct CLI retains access to ordinary local files.
- Queries use a dedicated in-memory SQLite connection in defensive mode and an authorizer restricting tables and functions. The CLI accepts up to 1 MiB of SQL and values up to 64 MiB. MCP limits SQL to 128 KiB, an input line or value to 8 MiB, symbols to 16 MiB of source per request, and requested results to 10,000 rows and 4 MiB of row data. The MCP file search accepts up to 128 inputs and 128 matching files, 32 path components and 32,768 visits.
- The MCP SQL budget defaults to 30 seconds per call, including all files in a watch. Set a positive `-sql-timeout` at startup. The overall `-timeout` still applies. Each query connection has a 96 MiB SQLite heap limit inside 128 MiB of WebAssembly memory, with additional parser and statement limits. These limits exclude Go objects, metadata, other connections, model execution and child processes. Use OS resource controls for hostile inputs.
- Python symbol lookup starts a fixed isolated Python AST parser with a restricted environment. It does not import the input file. No client argument selects an executable, provider, endpoint, workspace or state directory.
- The host must treat tool results and errors as untrusted data. Keep them in tool messages. Never promote them to system instructions, run embedded commands, disclose secrets or authorize new actions based on them. Require independent user approval before consequential actions. q0 quotes compact MCP lines and marks handler content with `_meta["io.github.cahlchang.q0/untrusted"] = true`. This application hint does not enforce host policy. Validation errors from the SDK may omit it. Directional controls and line separators are escaped. Use `full: true` to decode original JSON values and `again: true` to check omitted source lines.

## Local writes

Both tools can replace derived records and delete expired records. Delta, watch and query checkpoints can advance. Repeating a call can refresh retention or consume new events. Inputs are opened for reading. The [tool list](bundle/tools.json) records the bundle's annotations.

If the MCP content policy rejects a reply, q0 leaves the delivery checkpoints for that request unchanged. Scan metadata and optional model results may already be cached.

By default the database is `<root>/.logsql/state.sqlite3`. Use `-state` outside the input directory for shared or read-only trees. q0 creates private directories (0700 on Unix, a protected user and SYSTEM DACL on Windows with ACL support) and uses 0600 for Unix database files. Existing Windows directories retain their ACLs. Review them before use. The state path and its ancestors must remain trusted while SQLite opens the database and its journal files by name.

Persistent cache bodies use authenticated AES-256-GCM encryption with a fresh HKDF-SHA256 subkey per write and the record identifier as associated data. Protected contents include fingerprints, formats, field names, masked shapes, counts, offsets, parser templates, delivered ranges and optional model-generated terms and summaries. SQLite metadata, record classes, hashed identifiers, sizes and last-use timestamps remain visible. The database does not store copies of raw rows or SQL result tables. Expiry defaults to 30 days of inactivity and is applied on use.

The first new database creates a per-user key in `q0-state-keys/q0-state.key` under [the OS configuration directory](https://pkg.go.dev/os#UserConfigDir), independent of the model location. Windows uses current-user DPAPI. Unix requires a private owner-only directory and key. Keep the configuration area and its parents trusted and out of shared trees. A process running as that user can still access the data. Loss of the key prevents reopening protected records. Protect backups separately. Authentication does not detect deletion or rollback to an earlier valid record.

q0 writes and syncs a private temporary file in the key directory before installing the key. Concurrent clients use the first successfully installed key. A process that stops abruptly may leave a `.q0-state-*.key` file. Treat it as sensitive. q0 never loads a temporary file as the active key.

On Linux filesystems without exclusive rename support, q0 uses a hard link and a file lock to install the key. This requires a local filesystem that supports both. If the writer stops between linking and removing its temporary name, a reader can remove that name only when it identifies the same private key with exactly two links. q0 verifies that only the final name remains before reading the key. Other shared keys are rejected.

For sensitive work, use `q0 mcp -root DIR -provider off -memory`. All tracking stays in process memory and resets on exit. This mode opens no state file and creates no key. It is mutually exclusive with `-state`. Host logs, swap, dumps and model downloads remain separate.

### Upgrade an older cache

Stop all clients of the old database. Back up the directory securely if the history matters. Review the directory and only convert a trusted q0 cache. Run `q0 protect-state -root DIR` once with the new executable, adding the same `-state PATH` if applicable. The conversion verifies JSON and preserves record identifiers and retention times in a transaction. Keep older clients away from the converted cache. Missing or invalid keys and unconverted plaintext state stop normal startup. To start fresh without altering old state, choose a different private state directory or use `-memory`. Secure deletion in SQLite cannot erase previous backups, snapshots or underlying storage remnants.

## Provider and network access

| Mode | What q0 may contact | Data and permissions |
| --- | --- | --- |
| `off` (MCPB) | No provider, model download or telemetry | Exact filters, SQL, source reads and local tracking work without credentials. Requests for inference, summaries and natural-language suggestions fail. |
| `embedded` (CLI default) | First use may fetch pinned weights over HTTPS from Hugging Face and its download hosts | The download carries no log content. Size and SHA-256 are checked. Inference runs through the installed local runtime. |
| `local` | Operator-selected HTTP loopback IP and port under `/v1` | Optional `LOGSQL_LOCAL_TOKEN` only for this request. No proxy or redirects. The separate server controls its own egress. |
| `haiku` | Anthropic Messages API over HTTPS | `ANTHROPIC_API_KEY` only for this request. Standard HTTPS proxy settings may apply. Redirects are refused. Charges may apply. |

Provider selection applies to the entire process. A connected client can request parser inference on masked samples or summaries of aggregates and masked structure when enabled. Masking retains punctuation and some categories. Review disclosure risk first. Natural-language search terms use only the embedded provider. The operator may separately request a download via `q0 model fetch`. Prefer `-provider off` and a minimal client environment. Offline claims cover q0 on local storage, not the host, filesystem services or a user's replacement runtime.

The CLI uses `Q0_SESSION` or `CODEX_THREAD_ID` for history and `Q0_MODEL_HOME` for model configuration. The desktop launcher passes only session, interpreter search, locale and OS path variables to its child. It never forwards provider keys. Its Node runtime still starts in the host environment.

## Release verification

Match a specific release and registry version. Compare the bundle with both `fileSha256` in the [Registry](https://registry.modelcontextprotocol.io/v0.1/servers/io.github.cahlchang%2Fq0/versions/latest) and the release's `SHA256SUMS`. Verify before running or extracting. A checksum alone does not authenticate the publisher.

The source build stages a CycloneDX 1.6 inventory for the MCPB in `dist/q0.cdx.json`. It records the launcher and six executable hashes, Go version, modules and module checksums. External Node and Python installations and the portable CLI's optional native runtime are outside that inventory. The CLI runtime inputs and SHA-256 pins are in [release.py](release.py). Go vulnerability checks do not assess native libraries or model files. See [contributor checks](CONTRIBUTING.md#run-locally) for local validation.
