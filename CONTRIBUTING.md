# Contributing

Issues are welcome: what you were doing, what you saw, and what you expected. For anything larger than a small change, open an issue first, so that we agree on the problem before you write code.

This repository is a release copy: development and the full test suite run elsewhere, and each release arrives here as a commit. An accepted pull request is therefore applied there first and appears here with a later release.

## Building

Go at the version in `ops/pins.txt`. Every dependency is in `vendor/`, so the build needs no network:

```sh
GOFLAGS=-mod=vendor GOPROXY=off go build ./cmd/...
GOFLAGS=-mod=vendor GOPROXY=off go vet ./cmd/... ./pkg/... ./web/...
```

`docs/testing.md` describes the test suites; most of them need a prepared host. Two checks do not:
`ci/quick.sh` runs the quick gates, and `ci/ui/run.sh look` starts the app with example data and looks at its pages.

## A change

- Write the test first, and see it fail before the fix.
- Fix the cause, not the one case that showed it.
- What an admin may change belongs in the GUI, not in a file on the server.
- A change in what Paranoia does changes `docs/how-it-works.md` in the same pull request.
- A new dependency needs a reason: see `DEPENDENCIES.md`.
- A change of several modules raises the minor in `VERSION`: see "Versions" in `docs/testing.md`.
- Never put real keys, host names or personal data in code, tests or logs.

Contributions are accepted under the project's licence, AGPL-3.0.
