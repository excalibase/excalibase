# Sonar pre-check

SonarCloud failures cost a full CI round (about an hour). `scripts/presonar.sh` catches the rules that
actually failed our PRs before you push. It runs in 1-3 minutes and looks only at lines your branch changed
against `origin/main`.

```
scripts/presonar.sh               # lint the changed lines
scripts/presonar.sh --coverage    # also run unit tests and gate new-code coverage at 80%
```

Linux only (it needs `sha256sum` and the linux-amd64 golangci-lint build); on macOS run it in a container or let CI do it.
Changed lines are measured from the merge base with `origin/main`, so a branch behind main is not charged for main's changes.

CI runs the lint as the `Sonar pre-check` job on pull requests. It is **not a required check yet**
(`continue-on-error`): it informs, it does not block.

## What it covers

Config is `server-go/.golangci-presonar.yml` (a separate, narrow config; it does not replace any repo lint).

| Sonar rule | What | Linter |
|---|---|---|
| go:S3776 | cognitive complexity over 15 | gocognit |
| go:S1192 | literal repeated 3 times (production code only) | goconst |
| go:S107 | more than 7 parameters | revive argument-limit |
| go:S108 | empty block | revive empty-block |
| go:S978 | identifier shadows a builtin (`cap`, `len`) | revive redefines-builtin-id |
| go:S8209 | consecutive parameters of one type not grouped | gocritic paramTypeCombine |
| go:S8242 | `context.Context` stored in a struct | containedctx |
| go:S8213 | redundant import | staticcheck ST1019 |
| go:S2077 | dynamically formatted SQL | gosec G201, G202 |

Not covered: go:S8193 (unnecessary variable before a condition), go:S1186 (empty function), and the TypeScript and
shell rules. Fix those by reading the SonarCloud report.

## New-code coverage

`--coverage` runs `go test ./...` (unit tests only) and computes the share of changed, coverable lines that
the profile covers (`scripts/presonar/newcov.py`, same exclusions as `sonar.coverage.exclusions`). SonarCloud uses
the integration-tagged profile from CI, so a local unit-only number is a lower bound: a pass is a pass, a fail
may be covered by an integration test.

## Self-tests

`scripts/presonar.sh --selftest` checks the lint config against fixtures that trip each rule and runs the whole script in a throwaway repo (a real violation fails, a branch behind main does not), and `python3 -m unittest discover -s scripts/presonar` tests the coverage maths.

## Calibration

Run against the pushes of five merged PRs (#652, #659, #663, #676, #680) and compared with what SonarCloud reported:
10 of 18 Sonar issues on covered rules were found (recall 56%) and 10 of 16 reported (file, rule) pairs were real
(precision 62%, about 70% once goconst ignores tests, as Sonar does). Misses are mostly go:S3776 (gocognit and Sonar
count some constructs differently) and go:S8209 inside closures. Treat a clean run as a strong hint.
