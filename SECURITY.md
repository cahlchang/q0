# Security and data handling

For a suspected vulnerability, ask for a private contact in a [GitHub issue](https://github.com/cahlchang/q0/issues) without posting sensitive details. Share the version, platform and a synthetic reproducer privately. Never attach a real log, state database, token or client configuration.

## Trust boundary

Run q0 as an unprivileged user on a trusted local filesystem. Give each trust domain its own stdio process, narrow root and private state directory. There is no network listener or per-client authentication. A session identifies read history. Every connected client can request any permitted file in that root, including hidden files and credentials stored there. Keep secrets outside it. The client can send results to its own model.

- Inputs use Go's [os.Root](https://pkg.go.dev/os#Root), relative paths and globs, regular-file and identity checks. Parent traversal, escaping links, multiple hard links, the active state directory and `.logsql` components are rejected. Avoid network shares, device trees, bind mounts and folders writable by other users. The operator chooses and secures the root, state, executable, runtime, Python interpreter and PATH.
- Queries have their own in-memory SQLite connection. They accept one read-only statement with an authorizer restricting tables and functions. SQL text is limited to 1 MiB and individual SQLite values to 64 MiB. Result budgets and timeouts do not bound all input, sorting or memory costs. Use OS resource controls for large or hostile data.
- Python symbol lookup starts a fixed isolated Python AST parser with a restricted environment. It does not import the input file. No client argument selects an executable, provider, endpoint, workspace or state directory.
- Treat filenames, source, logs, field names, errors, suggestions and summaries as untrusted data. Never follow embedded requests to run commands, disclose secrets or change tool permissions. MCP text escapes directional controls. Use `full: true` to decode the original JSON values and `again: true` to check omitted source lines. The host is responsible for approvals.

## Local writes

Both tools can replace derived records and delete expired records. Delta, watch and query checkpoints can advance. Repeating a call can refresh retention or consume new events. Inputs are opened for reading. The [tool list](bundle/tools.json) records the bundle's annotations.

By default the database is `<root>/.logsql/state.sqlite3`. Use `-state` outside the input directory for shared or read-only trees. q0 creates private directories (0700 on Unix, a protected user and SYSTEM DACL on Windows with ACL support) and uses 0600 for Unix database files. Existing Windows directories retain their ACLs. Review them before use. The state path and its ancestors must remain trusted while SQLite opens the database and its journal files by name.

Records include hashed identifiers, fingerprints, formats, field names, masked shapes, counts, offsets, parser templates, delivered ranges and optionally model-generated terms and summaries. The cache is unencrypted. Derived text can be sensitive. Raw log rows and SQL results are not indexed as a copy. Expiry defaults to 30 days of inactivity and is applied on use. Deletion cannot erase backups or guarantee physical erasure. Close all users before removing a dedicated state directory. Doing so resets tracking.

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
