# Working on hl-agents

Rules for coding agents and people.

[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) says which folder to open, how to add a reconciler and what each word means.

## Checks

CI runs these on every pull request. Run them before you push:

```bash
gofmt -d .    # prints nothing when the code is formatted
go vet ./...
go test -race -count=1 ./...
(cd example && HL_SPEC=. go run ../cmd/hl check)
```

CI also runs the tests that start real Rex sessions and Podman containers. If you changed `internal/runner` or `internal/rex`, or the Rex release in `modules/fleet/fleet.cue`, run them on a Linux machine with `rex`, `podman` and `krun` in `PATH`, `passt` in `/usr/bin`, and access to `/dev/kvm`:

```bash
go test -tags integration -run Integration -count=1 ./internal/runner
```

Set `HL_TEST_RUNTIME=crun` to use plain containers instead of microVMs, as CI does. The tests use their own Rex server and container names, so they can run on a machine that runs agents.

If you changed `docs/`, also run `hugo --gc --minify` in that folder.

## Code

- Prefer the simple solution over the clever one, and match the style of the surrounding file.
- Search for an existing helper before you write one.
- Change only what the task needs. Mention other problems in the pull request instead of fixing them.
- GitHub API calls go in `internal/github`, one method per operation, and only that package imports go-github. Other packages ask it for what they need and make the decisions.

## Comments

Write a comment only for what the code can't say: a reason, a constraint, or a surprise in another program. Most functions need none.

- Before you explain code, try a better name or a simpler shape.
- Keep it to one line. Use more only when a reader would otherwise break something.
- Don't comment a private field, helper or test whose name already says it.
- Exported names get one sentence, plus what a caller must know to use them safely.
- Describe the code as it is. History, issue numbers and what you changed go in the commit message.
- When you change code, update or delete the comments it makes wrong.

## Tests

Use Go's standard library only: no assertion library, and no scripts in other languages.

- Start a bug fix with a test that fails without it.
- Test what a caller sees, not private details, so refactoring doesn't break the test.
- Look for a fake or helper in the package's tests before you write one.
- When a test needs GitHub, give the real client the fake in `internal/github/githubtest`. Write a small handler, served with `githubtest.Transport`, only when one odd answer is the point.
- In `internal/dispatcher`, build the server with `newTestServer` and its agents with `testAgent`. Set only what your test is about.
- Don't wait with `time.Sleep`. Wait for an event, or run the test in `testing/synctest`, which has its own clock.
- Use a table when only the data differs. Otherwise, write separate tests.
- Say what you got and what you wanted in every failure message.
- Never skip, delete or weaken a test to make it pass. Find out whether the code or the test is wrong.

## Docs

- When a change makes an existing page wrong, correct that sentence, table row or example.
- Add an entry to the reference for a new option, command or endpoint.
- Leave new pages, guides and longer explanations to issues that ask for them.
- Keep the status of a decision record in `docs/decisions/` to one word, such as `Proposed` or `Accepted`. What's built, what's missing and what wasn't tested go in its other sections.
- Follow [`docs/STYLE.md`](docs/STYLE.md).

## Commits

Use [Conventional Commits](https://www.conventionalcommits.org) for commits and pull request titles. [release-please](https://github.com/googleapis/release-please) builds releases and the changelog from them, so don't edit `CHANGELOG.md`.
