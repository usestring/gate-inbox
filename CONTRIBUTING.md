# Contributing

Issues and pull requests are welcome. For a large change, open an issue first so the design can be
agreed before the code is written.

## Building and testing

You need Go (the version in `go.mod`), tmux 3.1 or newer, and git.

```bash
go build ./...
go vet ./...
gofmt -l .                                   # must print nothing
scripts/ci-test.sh                           # the suite exactly as CI runs it
```

`scripts/ci-test.sh` is the command CI runs, so a green run here is a green run there. It pins the
locale (UTF-8), `TERM` and `CGO_ENABLED=0`, runs `go test -json -count=1 ./...` inside
`scripts/test-tmux-isolation.sh`, and fails if a test skips without being listed in
`ci-allowed-skips.txt`. Give it packages to run part of the suite, with `--no-report` because the
skip allowlist only holds for the whole suite. A plain `env -u TMUX CGO_ENABLED=0 go test ./...` is
fine for quick iteration, but it uses your shell's locale and `TERM`, so it is not what CI runs.

Many packages drive a real tmux server, so run the tests on a machine where tmux can open its
socket. `internal/ui` is the slow one: `-short` skips its wall-clock tests, and
`scripts/shard-test.sh` splits it across processes. [`README.md`](README.md#development) has the
details.

Coding agents testing locally follow [`AGENTS.md`](AGENTS.md): `-short` on changed packages
only, with the full suites left to CI.

### Pre-push tests

The hook is optional. Agents should keep using focused package tests rather than enable it:

```bash
# Optional local short checks; agents should use focused package tests.
git config --local core.hooksPath .githooks
```

When enabled, each push runs Go tests with `-short` and native result caching,
through the tmux isolation check. It then runs every `scripts/*.test.sh` suite. A failed command
blocks the push. Tests that need
live accounts, transcripts or other opt-in fixtures still require their documented environment
variables; the hook does not enable them automatically. It runs one Go package at a time and
defaults GOMAXPROCS to 2. CI retains the full uncached E2E suite. Run `.githooks/pre-push` to check locally.

### Changing the state.db schema

A schema change is a new numbered goose migration in `internal/store/migrations/`, with an up and a
down step, never an edit to a shipped one. [`docs/state-db-migrations.md`](docs/state-db-migrations.md#writing-a-migration)
has the rules and the tests that check them.

### Performance

`scripts/perf-gate.sh` holds a scratch board over a synthetic one shaped like an operator's and
reports its poll passes, tmux commands, board listings, CPU, heap and RSS as JSON. `run` measures
one build against generous budgets, which is what the Perf gate workflow does on pull requests that
change the poll, tmux and ui code; `compare --base REV --head REV|DIR --runs 3` measures two builds
alternately and judges each metric against the runs' own noise. A change that could move the
board's cost shows `compare`'s numbers in its pull request.
[`docs/performance/perf-gate.md`](docs/performance/perf-gate.md) has the details.

### Mutation testing

A test is evidence only if it fails when the code under it breaks. `scripts/mutation-test.sh` runs
[gremlins](https://github.com/go-gremlins/gremlins) (pinned to v0.6.0) on one package: it plants
small faults and reports which ones no test catches. It is opt-in and report-only, CI does not run
it, and it never fails on a low score.

```bash
scripts/mutation-test.sh ./internal/keyconfine [--out report.json] [--workers 2]
```

Run it outside any agent sandbox, because the tests start tmux. Score only code where a missed fault
does real damage (secrets handling, permission and safety gates, data the board parses or delivers,
contracts other tools read), and read each `LIVED` mutant there: either add an assertion to an
existing test that kills it, or record why it is equivalent. A surviving mutant anywhere else is not
a reason to write a test.

### Tests and your live tmux server

The suite is built so it cannot reach the tmux server you are working in, even when `go test` runs
inside a tmux pane (the `env -u TMUX` above is a courtesy, not the safeguard):

- Every test package that starts a process has a `TestMain` that calls `tmuxtest.Main`, `Run` or
  `Guard` from `internal/tmuxtest`. Importing that package unsets `TMUX` and `TMUX_PANE` and points
  `TMUX_TMPDIR` at a fresh directory for the run; the teardown kills every server in that directory
  by `-S` path and removes it. It also puts a `tmux` shim first on `PATH` that adds `-f /dev/null`,
  so no test server loads your `~/.tmux.conf` or its plugins, and the next run reaps the servers of
  a run that was killed or timed out before its teardown.
- A test that starts its own server takes its socket from `tmuxtest.Socket(t, family)`, which kills
  that server when the test ends, pass or fail. The teardown would sweep up a server a test forgot,
  so it does not go unnoticed: a package whose tests finish with a server still answering in its
  private directory fails, and the report names the socket (it carries the family), its pid, its
  sessions, the directory of each pane and which of the suite's own variables it started with.
- A test binary started with a verb (`rename`, `_finish-stop`, `mcp`) instead of go test's flags
  returns at once from `tmuxtest.Run` without running a test. A pane told to run `$GATE_INBOX_BIN`
  runs the test binary, and it used to run the package's whole suite there until the pane was
  killed, leaving a server behind. A verb a test needs to run for real is handled in `TestMain`
  before `Run`, as the hook stand-ins are.
- A child process gets `tmuxtest.Environ()` (or `tmuxtest.ScrubEnv(env)`), never `os.Environ()`.
- A raw `tmux` command in a test names its server with `-L` or `-S`, or goes through `tmuxOn`,
  `tmuxOnSocket`, `tmuxCmd` or `tmuxtest.KillServer`. Never write a bare `tmux kill-server` or
  `kill-session`.
- A test that fakes the `TMUX` a pane would carry builds it from `tmuxtest.SocketPath`, not a
  literal `/tmp/tmux-<uid>/...` path.

`internal/tmuxtest/static_test.go` enforces the last three rules. In a test binary,
`internal/tmuxguard` panics on any driver command whose socket resolves into tmux's default socket
directory or into one inherited through `TMUX` or `TMUX_TMPDIR`. `scripts/test-tmux-isolation.sh`
runs the whole suite with `TMUX` pointed at a sentinel server and fails if the server loses or gains
anything. CI runs the suite through it.

CI runs the same checks on every pull request, plus a gitleaks scan of the full history. It needs
no secrets, so it runs on a fork as-is. A test that skips needs an entry in `ci-allowed-skips.txt`,
or the job fails. That keeps a suite that silently skipped from counting as a pass.

## Pull requests

- One concern per pull request. Say what changed and why, and how you checked it.
- Add or update tests with the change.
- A recording is optional for a change to what the board draws:
  [`tools/capture/README.md`](tools/capture/README.md) shows how to make one.
- Keep upstream's attribution intact. Files that came from the upstream project keep their
  existing notices, and `NOTICE` names it and records the fork. A bug that also exists upstream is worth reporting
  there too.

## Pull request titles and releases

A pull request title becomes the commit subject on `main` when squash-merged.
[Conventional Commit](https://www.conventionalcommits.org/) prefixes are optional.
A title such as `fix(ui): keep the triage drain open` gives release automation a type to use
when choosing a version bump and grouping release notes.

| Type | Release |
| --- | --- |
| `feat` | minor (`0.1.8` to `0.2.0`) |
| `fix`, `perf`, `revert` | patch (`0.1.8` to `0.1.9`) |
| `refactor`, `chore`, `docs`, `ci`, `test`, `build`, `style` | none |
| any type with `!` (`feat!: ...`), or a `BREAKING CHANGE:` footer | major (`0.x` goes to `1.0.0`) |

On every push to `main`, the release workflow runs
[release-please](https://github.com/googleapis/release-please) over the commits since the last
release. When they call for one, it opens a Release PR titled `chore(main): release <version>`, or
updates the one already open. That PR bumps `.release-please-manifest.json` and adds the release
notes, grouped by type, to `CHANGELOG.md`. Merging it tags the merge commit `v<version>` and
publishes a GitHub Release with those notes, and goreleaser then attaches the binaries to it.
Commits with an unrecognized subject or a non-releasing type appear in the next release's compare
link. Pushing a `v*` tag by hand still releases that tag through goreleaser alone.

The release workflow opens the Release PR as a GitHub App, so CI runs on it like any other PR. The
app's client ID is the `RELEASE_APP_CLIENT_ID` Actions variable, and the app trusts `release.yml` on
`main` through OIDC, so no key is stored.

## Licence

Gate Inbox is licensed under [Apache-2.0](LICENSE). Under section 5 of that licence, anything you
submit for inclusion is licensed under the same terms, unless you say otherwise.

## Security

Do not open a public issue for a vulnerability. [`SECURITY.md`](SECURITY.md) explains how to report
one privately.
