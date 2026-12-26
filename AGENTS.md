# Repository Guidelines

## Working with the Go service

- For command behavior and permissions, see [docs/commands.md](docs/commands.md). For terminology and decisions on authorization, moderation and host matching, see [GLOSSARY.md](GLOSSARY.md) and [docs/adr](docs/adr/). The [README](README.md#开发说明) maps the packages.
- For database upgrades, Python 1.0 migration, live testing or recovery, read [docs/CUTOVER.md](docs/CUTOVER.md) first. Keep existing numbered SQL migrations intact; add new versions under `internal/storage` with the matching upgrade checks and tests. SQL files are embedded build inputs.
- Use `-demo` for offline runs. `-check` can create or upgrade the configured database; point it at a disposable copy. Normal startup writes to Discord even with workflows disabled. Obtain explicit authorization before connecting to a live service, deploying, or using real backups.
- Keep credentials, operational configuration, databases, private templates and incident records out of Git. Use synthetic fixtures and `config.example.toml` for examples.

## Coding Style

Use `gofmt` for touched Go files. Use four spaces, typed public helpers and Ruff for Python tools. Keep the service independent of Python and the migration tools usable with the Python standard library.

- Start from first principles: before choosing an approach or an edit location, confirm the intended outcome, platform constraints, existing external contracts, evidence strength, and the conditions that must keep holding. When principles conflict, return to the original goal and the evidence to justify the trade-off; when new facts invalidate an earlier judgment, revise the design instead of defending it.
- Prefer general mechanisms to special cases. Check whether the needs share the same semantics or invariant, then extend the common mechanism; keep genuine differences explicit, and do not build a universal abstraction before a shared need exists.
- Fail fast and avoid silent degradation. When a constraint fails or a result cannot be confirmed, stop the related operation and propagate an error with context. Expected recovery paths must be semantically explicit and visible to callers; never guess success for an unknown state.
- Maintainability first. Code and docs should let a later maintainer understand, verify, and change them without relying on unwritten history; keep responsibilities, data flow, and error paths clear. New modules, abstractions, or complexity must solve a real problem, and unrelated responsibilities must not pile into a single file.
- Keep it simple: choose the simplest solution that fully solves the current problem, and follow the 60/95 rule — cover 95% of scenarios with 60% of the complexity, deferring extreme cases that lack real evidence until they actually occur. This does not excuse skipping existing external contracts or risk-proportional verification, nor spending effort on unrelated fallbacks, tests, or logic validation during rapid iteration.

## Testing Rules

- Add regression tests for observable changes, including realistic failure paths. Use temporary SQLite files, simulated Discord and controlled clocks. For external writes, check request counts and recovery after interruption as well as the user response.
- Run focused package tests during development. With modules cached, run `bash tools/acceptance.sh` before submission. It runs `go vet`, the Go suite, an isolated build and offline rehearsals. Check for skipped Python or systemd checks; report any missing evidence.
- For scheduling, concurrency or restart changes, also run the long simulation and race tests in the [development instructions](README.md#开发说明).

## Commits and Pull Requests

Use scoped Conventional Commits, e.g. `fix(moderation): recheck source access`. Explain user-visible effects, affected packages, linked issues and test results. Include redacted screenshots or logs for Discord UI or message-output changes.

## Language Rules

Write code comments in English; use Simplified Chinese when communicating with users in issues, PRs, or assistant responses; use English for all communication and instructions with subagents.
