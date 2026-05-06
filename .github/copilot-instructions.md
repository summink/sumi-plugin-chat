# Copilot instructions for `sumi-plugin-chat`

## Build and test commands

This repository is a single-package Go plugin with no dedicated lint configuration and no `*_test.go` files at the moment.

- Build the plugin from the repo root: `go build .`
- Run the current test suite: `go test ./...`
- Run tests for just this package: `go test .`
- Run a single named Go test when tests exist: `go test . -run TestName`

There is no repo-specific lint command checked in. Do not invent one in changes or documentation unless the repository adds lint tooling.

## High-level architecture

- `main.go` is the entire runtime entrypoint. The plugin is a single `main` package; there are no internal packages yet.
- `manifest.json` is embedded into the binary with `//go:embed` and loaded during `init()`. Treat manifest changes as runtime changes, not just release metadata updates.
- `mainCommand()` builds the CLI surface with the `github.com/InkShaStudio/go-command` fluent API. The current plugin exposes one command, `hello`, with one optional `target` argument defaulting to `world!`.
- `main()` does not execute the command directly. It wraps the command with `common.WithCommand(cmd)`, registers it through `command.RegisterCommand(...)`, and then calls `Execute()`. New commands should follow that same registration path so they remain compatible with the Sumi plugin command system.
- `README.md` documents the current user-facing behavior (`sumi hello [target]`), so command surface changes should be reflected there.

## Key repository conventions

- Keep `manifest.json`, README usage text, and release metadata aligned. This repo uses the manifest for both runtime registration and release automation.
- The release workflow in `.github/workflows/release.yml` reads `manifest.json` to build the matrix of supported platforms. If you add or remove target platforms, update the manifest rather than hardcoding workflow changes elsewhere.
- Release Please is configured in `release-please-config.json` to bump `manifest.json`'s `version` field as part of releases. Do not manually create parallel version sources.
- The release workflow derives the shipped binary name from `manifest.json`'s `name` field by splitting on `-plugin-`. Preserve that naming convention when renaming the plugin, or update the workflow and manifest together.
- `build/` is already gitignored and is the expected local output directory for artifacts, matching the release workflow.
- This repository still contains scaffold-style placeholder values (`my-plugin`, `myplugin`, and "Say Hello"). When changing product identity, update all user-facing and release-facing references together rather than fixing only one file.
