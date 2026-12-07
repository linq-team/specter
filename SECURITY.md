# Security policy

## Reporting a vulnerability

Report vulnerabilities privately through GitHub's
[private vulnerability reporting](https://github.com/linq-team/specter/security/advisories/new)
(**Security > Report a vulnerability** on this repository). Only maintainers can see the report.

Please do not open a public issue, discussion or pull request for a vulnerability.

Include:

- What is affected: version or commit, and the component (`/ingest`, `/ws`, the page, the Helm chart, the Vector or Terraform examples).
- Steps to reproduce, or a proof of concept.
- The impact you see.

## What to expect

| Step | Target |
| --- | --- |
| Acknowledge your report | within 3 business days |
| Confirm the issue and share a fix or a plan | within 30 days |
| Public disclosure | coordinated with you, up to 90 days after the report |

We keep you updated in the advisory, credit you in it unless you prefer otherwise, and request a CVE where one applies.

## Supported versions

Only the latest release gets security fixes. Fixes land on `main` and ship in the next release.

## Scope

Specter has no built-in login by design: it is meant to run behind your own authentication.
These are deployment issues, not vulnerabilities:

- The map exposed without an authenticating proxy.
- `/ingest` exposed without `SPECTER_INGEST_TOKEN`.
- Other misconfiguration of your deployment, proxy, tunnel or cluster.

See [docs/authentication.md](docs/authentication.md) for how to deploy it safely. A way to bypass the ingest
token, or to reach data or behavior that a correct deployment should block, is in scope.
