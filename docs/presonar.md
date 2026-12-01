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

## Local SonarQube (same rules as SonarCloud)

`scripts/presonar.sh` is the fast check. For the full picture, `scripts/sonar-local.sh` runs a local SonarQube Community
Build (pinned by digest, bound to 127.0.0.1:19000, container `presonar-sonarqube`) loaded with our real SonarCloud
"Sonar way comprehensive" profiles and a copy of the SonarCloud "Sonar way" gate.

```
scripts/sonar-local.sh start         # first start imports the profiles and the gate (a few minutes)
scripts/sonar-local.sh scan          # analyse this branch, print the new issues and the gate
scripts/sonar-local.sh stop          # stop it; the data stays
scripts/sonar-local.sh gaps          # SonarCloud rules the Community build lacks
```

- **Kernel setting.** SonarQube needs `vm.max_map_count` of at least 262144. `sudo sysctl -w vm.max_map_count=262144`
  lasts until reboot; the persistent form is a file `/etc/sysctl.d/99-sonarqube.conf` containing
  `vm.max_map_count=262144`. Creating that file is the machine owner's call. The script stops with this message if the value is low.
- **New code.** Community has no pull request or branch analysis, so the script analyses the merge base with `origin/main`
  once (cached until main moves), analyses your checkout, and reports the issues your branch added, the way SonarCloud
  tracks a PR against its target. Coverage and duplication are measured over the changed lines.
- **Coverage.** The gate's coverage condition only counts when the analysis had a coverage report; otherwise it is shown as
  skipped. `scripts/sonar-local.sh scan --coverage` runs the unit tests first, which undercounts (CI uses the integration-tagged profile), so a failure there may be covered by an integration test.
- **Credentials.** A local admin password and token are created on first start in `~/.config/presonar` (mode 600) and are never printed.
  Data lives in `~/.local/share/presonar-sonarqube`; set `PRESONAR_SONAR_DIR` to put it on a bigger disk (the image alone is 1 GB and the indexes grow). Credentials never appear on a command line.
- **Linux only.** It needs docker, curl, jq and python3. Heavy machine? Run scans one at a time.
- **Gaps.** The Community build lacks some SonarCloud rules, so a clean local scan is a strong hint, not a guarantee:
  go: only 22 of 81 rules exist locally. Missing and not replaceable: go:S2077 (dynamic SQL) and the 2026 additions go:S8193, S8209, S8213, S8242 and go:S978, which `scripts/presonar.sh` covers with golangci-lint (except S8193). shell (23 rules), plsql (132) and githubactions (45) have no analyzer in the Community build, and secrets has 30 of 357. `scripts/sonar-local.sh gaps` lists them all.

Calibration against SonarCloud on past PRs: the local scan found 5 of 8 SonarCloud issues on two platform PRs with no false
alarms (#680 at `49a75b73`: the 3 go:S3776 in the new test file; #670 at `5f864da4`: go:S3776 and go:S1192; the 3 misses are go:S2077, a SonarCloud-only rule).
