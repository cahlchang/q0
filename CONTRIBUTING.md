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

## Send a patch

Keep the change focused and describe how to reproduce the previous behavior. For a parser, include an ambiguous or malformed input alongside the successful example. For a checkpoint change, test an interrupted read and an append. Include the exact CLI or MCP output if it changes, and update the corresponding [README example](README.md#try-it).

Use `gofmt` on changed Go files. Keep logs, model weights, local state and credentials out of commits. Please use synthetic data in public issues, tests and pull requests.
