# Agent instructions

Read [VISION.md](VISION.md) before you start. It says what agent-kernel is for, and it ends with an accept/resist test. Check your change against that test. If the task asks for something the test says to resist, stop and say so instead of building it. Where VISION.md and the code or `docs/` disagree, follow the note at the top of VISION.md.

Before you write or change a test, read [Writing tests](docs/development.md#writing-tests).

A change a user can see (a command, flag, setting, dashboard label or chat behavior) updates its docs page in the same PR. `go test ./cmd/ak -run Docs` checks that the `ak` commands, flags and `AK_*` settings the docs name exist and that every `docs/` path the code and docs cite resolves.
