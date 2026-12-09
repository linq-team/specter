---
ticket: sp-6eae
concepts: []
new_concepts: []
paths:
  - .github/CODEOWNERS
  - CONTRIBUTING.md
  - plans/sp-6eae.md
contracts_changed: []
acceptance:
  - ".github/CODEOWNERS no longer exists, and `find . -name CODEOWNERS -not -path './.git/*'` prints nothing"
  - "`grep -rn CODEOWNERS CONTRIBUTING.md` prints nothing (no dead link left behind)"
tests: []
decisions: []
epic:
---

Delete `.github/CODEOWNERS` so the dev-workflow org rulesets do not demand code-owner approval
(decided by Brian 2026-12-09, Jonathan agreed: any one approval merges). Update the Review section
of CONTRIBUTING.md, which linked to the file and said the maintainer must approve, to match.
