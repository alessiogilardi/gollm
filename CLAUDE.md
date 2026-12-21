@AGENTS.md

## Review by Codex

Codex CLI is the reviewer of your work. After finishing a change and passing `make check`, and before
reporting it done or merging it, run the review from the repo root (allow up to 10 minutes):

- uncommitted work: `codex exec review --uncommitted`
- a feature branch: `codex exec review --base main`

Check each finding against the code. Fix the ones that hold, then review again if the fixes changed
behaviour. The review is complete when every finding is either fixed or rejected with a reason; give
the user both lists. If Codex cannot run, say that the change is unreviewed.

This section lives here rather than in `AGENTS.md` because Codex reads that file too.
