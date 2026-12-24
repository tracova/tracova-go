# Contributing

Bug reports and pull requests are welcome. For a larger change, open an issue first, so that we agree on the shape before you write it.

```bash
git clone https://github.com/tracova/tracova-go && cd tracova-go
gofmt -l . && go vet ./... ./gin/... && go test -race ./... ./gin/...
TRACOVA_DSN=… go run ./examples/server     # a server that shows every way to report
```

- **No dependencies** in the main module: the standard library only. Integrations that need one are modules of their own, like `gin/`.
- **Never block or break the program.** A full queue drops and counts; wrong input is an error from `Init`, not a panic.
- **Nothing private by default.** What a new feature sends must be described in the README's privacy section.
- Go 1.23 must keep working; CI tests it and the latest version.
- Add a test, and a line to `CHANGELOG.md`.

`go.work` is committed on purpose: it joins the two modules, and keeps Go from picking up a workspace in a parent folder.

## Releasing

1. Set `Version` in `options.go` and add the version to `CHANGELOG.md`.
2. Set the same version of `tracova-go` in `gin/go.mod`. Merge to `main`.
3. Tag both modules at that commit:

   ```bash
   git tag v0.2.0 && git tag gin/v0.2.0 && git push origin v0.2.0 gin/v0.2.0
   ```

The `release` workflow checks that the tag, `Version`, `gin/go.mod` and the changelog agree, then creates the GitHub release. Never move a tag: Go's module proxy keeps the first one forever.
