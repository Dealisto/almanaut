# Contributing to Almanaut

Search [existing issues](https://github.com/Dealisto/almanaut/issues) first.
For a bug, include the version, installation method, platform, steps to
reproduce, expected result and actual result. Use the
[sample inventory](examples/inventory.yaml) or a minimal fictional example.
Remove credentials, tokens, internal names and addresses from logs and images.
For vulnerabilities, follow the [security policy](SECURITY.md).

For a feature request, describe the task you were trying to complete and where
the current workflow gets in the way.

Keep a pull request focused on one change. Explain how you tested it and update
the relevant [guide](docs/README.md). For Go changes, format changed files with
`gofmt`, include a regression test for fixes and run `go test ./...`. See
[Testing](docs/testing.md) for browser checks and additional validation.
