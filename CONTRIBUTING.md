# Contributing

Issues and pull requests are welcome. For anything bigger than a small fix, open an issue first so we can
agree on the approach before you write code. Specter stays small on purpose: one binary, standard library
first, no database, nothing persisted. [docs/architecture.md](docs/architecture.md) explains why.

Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## Issues and discussions

- **Questions and ideas** go to [Discussions](https://github.com/linq-team/specter/discussions). See [SUPPORT.md](SUPPORT.md).
- **Bugs, feature requests and docs problems**: [open an issue](https://github.com/linq-team/specter/issues/new/choose)
  with one of the forms. New issues get `needs-triage` until a maintainer looks at them.
- **Security issues**: never in public. Follow [SECURITY.md](SECURITY.md).

Triage adds a type label (`bug`, `enhancement`, `documentation`, `question`) and an `area/*` label. If we need
more from you, the issue gets `needs-info`; it closes automatically after 30 days without a reply. Reply with
the details and we will reopen it. Nothing else is closed by a bot.

Looking for a place to start? Try [`good first issue`](https://github.com/linq-team/specter/labels/good%20first%20issue)
or [`help wanted`](https://github.com/linq-team/specter/labels/help%20wanted). Comment on the issue before you
start so two people do not work on the same bug.

## Set up

You need Go 1.27.4 or newer (the `go` line in `go.mod`), Python 3 for the generator self-tests, Helm 4 if you
touch the chart, and Make. Docker is optional.

Clone the repo and run it as in the [README quick start](README.md#quick-start). `make run` uses the demo
config; for the example config, run `SPECTER_CONFIG=examples/config.example.json make run`. `make sample`
sends `Authorization: Bearer $SPECTER_INGEST_TOKEN` when that variable is set.

The page in `web/` is plain JavaScript embedded into the binary, with no build step. Restart `go run` to
pick up changes.

## Project layout

```
cmd/specter/      main and env vars
internal/         config, ingest, event, summary, hub, instantlogs, metrics, server
web/              the page, vendored MapLibre, basemap and edge location data
scripts/          send-sample, the pin checker, and generators for web/colos.json, the basemap and network names
helm/specter/     the Helm chart; ci/*.yaml are extra values files CI lints
examples/         example config, Vector configs, Cloudflare Terraform module
docs/             user documentation
```

[docs/architecture.md](docs/architecture.md#components) says what each `internal` package does.

## Run the checks

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs the same `make` targets on every pull request,
and again on `main` before each build is published. Run them before you push:

```sh
make check   # lint (gofmt, go vet, golangci-lint, actionlint), test (go test -race, self-tests), vuln, helm
make e2e     # browser tests, needs Node
make docker  # build the image
```

If you change a workflow, CI also audits it with [zizmor](https://docs.zizmor.sh/). The command to run the
same check locally (it needs `uv`) is in a comment next to that step in ci.yml.

`make help` lists every target. Linters and validators are pinned in the [Makefile](Makefile) and run with
`go run`, so beyond Go, Python 3, Helm 4 and Make, you install nothing extra. The zizmor check is the exception
and needs `uv`.

If you change a Vector config, run its unit tests as shown in
[examples/vector/README.md](examples/vector/README.md#tests). If you change the Terraform module:

```sh
cd examples/terraform/cloudflare && terraform init && terraform test   # Terraform 1.16+
```

Neither runs in CI yet.

## Pull request titles

Pull requests are squash merged, so the PR title becomes the commit on `main` and the changelog line. Write it
as a [Conventional Commit](https://www.conventionalcommits.org/); a check enforces this:

```
<type>(<optional scope>): <lowercase summary>
```

- Types: `feat`, `fix`, `docs`, `perf`, `refactor`, `test`, `build`, `ci`, `chore`, `revert`.
- Scope is optional; use an area when it helps: `ingest`, `web`, `helm`, `docker`, `vector`, `terraform`.
- Mark a breaking change with `!` (`feat(helm)!: rename ingest.token to ingest.existingSecret`) and explain the
  migration in the PR description.

Examples: `feat: add view cycling to kiosk mode`, `fix(ingest): reject lines over 1 MiB`,
`docs: explain tunnel token setup`. Commits inside your branch can say anything; they are squashed away.
No sign-off line is needed.

## Pull requests

- Keep one change per PR. A refactor and a feature are two PRs.
- Add or update tests for behavior changes.
- Update `docs/` in the same PR when you change a config field, env var, endpoint, chart value or log message.
  Operators grep for log messages, so treat them as part of the interface.
- Keep comments short and match the surrounding style.
- Avoid new Go dependencies when the standard library can do the job.
- Use `example.com` hosts and placeholder ids. No real company hosts, account ids or names.
- Fill in the PR template: what changed, why, the linked issue, and how you tested it. Attach screenshots for
  changes in `web/`.

### Review

- The maintainer is requested automatically ([CODEOWNERS](.github/CODEOWNERS)) and labels are added by path.
- Expect a first response within a week, usually sooner. If a PR sits quiet longer, a polite ping is welcome.
- A PR merges when CI and the title check pass and the maintainer approves. Reviewers may push small fixes to
  your branch or suggest changes; resolve threads you have addressed.
- PRs never go stale automatically. If one is abandoned, we may close it or finish it with credit to you.

## Dependencies

Use the latest stable version of Go, base images, GitHub Actions, Helm and Terraform providers. Pin images by
digest and actions by commit SHA.

Dependabot opens weekly update PRs, grouped by ecosystem and at least 7 days after each upstream release. It
covers Go modules, Docker images (the Dockerfile and the cloudflared image in the chart's `values.yaml`), GitHub
Actions, the e2e npm packages and Terraform providers.

Bump these by hand: the `go` line in `go.mod`, Helm and Node in the workflows, the tool versions in the
Makefile, zizmor, MapLibre, the tflint ruleset and the Vector image in
[examples/vector/README.md](examples/vector/README.md). `make pins` checks them against the newest releases,
and the weekly Pins workflow fails if one is still behind a release that is more than 7 days old (for Go,
as soon as a release is out). MapLibre is vendored: update `VERSION` and `INTEGRITY` in
`scripts/vendor-maplibre.sh`, then run it.

## Releases

[release-please](https://github.com/googleapis/release-please) keeps a release PR open that bumps the version
and updates `CHANGELOG.md` from the Conventional Commit titles. It bumps the chart's `version` and `appVersion`
through the `# x-release-please-version` comments on those two lines of `Chart.yaml`, so keep them. Merging
the PR tags `vX.Y.Z`, creates the GitHub release and runs
[.github/workflows/release.yml](.github/workflows/release.yml), which runs CI first, then publishes:

| Trigger | Image `ghcr.io/<owner>/specter` | Chart `oci://ghcr.io/<owner>/charts/specter` |
| --- | --- | --- |
| Push to `main` | `sha-<12 chars>` | `<next patch>-main.<run>` (prerelease: `helm` needs `--devel` or the exact version) |
| Release `vX.Y.Z` | `X.Y.Z`, `X.Y`, `sha-<12 chars>`, `latest` | `X.Y.Z` |
| Release `vX.Y.Z-rc.1` | `X.Y.Z-rc.1`, `sha-<12 chars>` (no `latest`) | `X.Y.Z-rc.1` |

Images are built for amd64 and arm64 with an SBOM; images and chart packages get a build provenance
attestation. Each chart's `appVersion` points at the image built in the same run. Pushing a `v*` tag by
hand publishes the same way, so limit who can create `v*` tags with a tag ruleset. GitHub creates both
packages private on their first push: an org owner then makes them public, so `docker pull`, `helm pull` and
`gh attestation verify` work without signing in.

To deploy every release automatically from another repo, set the repo variable `DEPLOY_DISPATCH_REPO`
(`owner/repo`) and the secret `DEPLOY_DISPATCH_TOKEN` (a token that can create repository dispatches there).
The workflow then sends a `repository_dispatch` of type `specter-release` with
`client_payload: {image_tag, chart_version, ref}`, where `image_tag` is `X.Y.Z` for releases and
`sha-<12 chars>` for `main`. Merging a release PR publishes and dispatches once, from the release tag.

The README's Scorecard and release badges are SVG files on the `badges` branch, which
[.github/workflows/badges.yml](.github/workflows/badges.yml) rewrites daily and after each release with
`scripts/gen-badges.py`, so keep that branch. They do not depend on a badge service answering in time.

## License

By contributing, you agree that your contributions are licensed under the [MIT License](LICENSE).
