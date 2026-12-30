# Contributing to q0

A small reproducer can be as useful as a patch. [Open an issue](https://github.com/cahlchang/q0/issues/new/choose) for unexpected results, installation trouble or a log layout you would like to query. Include a few invented lines and the output you expected.

## Run locally

Use Go 1.26 or newer. A local Python 3.8+ interpreter lets the Python source tests run. These checks do not require model weights or a provider account.

```sh
go test ./...
go vet ./...
go run . watch examples/checkout.logfmt
go run . source header parse.go
```

For a change to read tracking, build a local binary and run the [range comparison](examples/measure.py) against it.

```sh
go build -o q0 .
python3 examples/measure.py --q0 ./q0
```

In PowerShell use `go build -o q0.exe .` and `python examples/measure.py --q0 .\q0.exe`.

For MCP changes, run `go mod verify`, `python3 bundle/probe.py ./q0` and `govulncheck ./...`. The probe creates a temporary synthetic workspace. It checks discovery, both tools, schemas, annotations, errors, state, overlap and replay with the 2025-06-18, 2025-11-25 and 2026-07-28 protocols. For intentional tool changes, update the manifest descriptions, regenerate the snapshot with `python3 bundle/probe.py ./q0 --write-tools` and review the diff. The Linux workflow traces network system calls in the offline probe separately from downloads and advisory lookups.

## Agent benchmark

[examples/agent.py](examples/agent.py) is a small coding agent that only chooses file reads and submits a one-line fix or diagnosis. It contacts a separate llama.cpp server on 127.0.0.1. Use a trusted CPU server and local weights. The harness never executes predictions. Do not point it at a forwarding service. The following example uses llama.cpp b13000 and the pinned Qwen3-0.6B-Q8_0 GGUF from [weights.go](weights.go). Start the server separately and stop it after the comparison.

```sh
llama-server --offline --host 127.0.0.1 --port 8098 --cors-origins localhost --no-agent -m /path/to/Qwen3-0.6B-Q8_0.gguf -a Qwen3-0.6B-Q8_0 -ngl 0 -t 4 -tb 4 -np 1 -c 4096 --reasoning off --no-webui --no-cache-prompt --no-slots
python3 examples/agent.py --q0 ./q0 --port 8098 --model Qwen3-0.6B-Q8_0 --repeats 2
python3 examples/agent.py --q0 ./q0 --port 8098 --model Qwen3-0.6B-Q8_0 --repeats 2 --locate
```

Each pair uses the same executable and a fresh workspace per run. One arm always sets `-again`. The other tracks delivered lines and lets the model request replay. Order alternates by task and repetition. The model has up to three range choices and a final answer. The separate `--locate` condition starts with a fixed keyword search and requires an explicit replay to repeat a range. Compare within each condition.

Three Python fixes require the expected line and replacement AST. Three incident questions require the exact value and evidence line. Malformed answers count as incorrect. Infrastructure errors or missing usage invalidate the run. The output includes every choice, the sum of prompt and completion tokens from every model response and wall time from the first action through grading. This includes repeated context and tool execution, excludes model startup and fixture creation, and does not add cached tokens twice. Record the server build, weight hash, flags and hardware with the JSON. Repeated trials of six tasks are a smoke test. They cannot establish equal accuracy or general savings. Check critical citations with `-again` before relying on them.

## Release checks

Use a trusted, clean checkout and private build cache. Run `python3 release.py` and `python3 bundle/check.py dist/q0.mcpb dist/server.json` on the target host. Compare the six platform builds with the hashes in the MCPB inventory. Verify the release checksums from `dist/` before extraction. The CycloneDX file covers the MCPB only. The native runtime archives for the standalone CLI have separate pins in the build script.

Local builds stage metadata in `dist/`. Never upload rebuilt bytes under an existing tag. For a new version, update the Go version constant, release script and bundle manifest together. After reviewing the staged artifacts, `python3 release.py --update-metadata` refreshes the source tree's registry, WinGet and Homebrew definitions. Recheck the staged output and use those exact files for the approved release. The source-only formula under `packaging/` is separate. Publishing to the Registry requires a manual tag workflow with the publish input selected, after the six bundle checks.

## Send a patch

Keep the change focused and describe how to reproduce the previous behavior. For a parser, include an ambiguous or malformed input alongside the successful example. For a checkpoint change, test an interrupted read and an append. Include the exact CLI or MCP output if it changes, and update the corresponding [README example](README.md#try-it).

Use `gofmt` on changed Go files. Keep logs, model weights, local state and credentials out of commits. Please use synthetic data in public issues, tests and pull requests.
