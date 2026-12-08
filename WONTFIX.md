# WONTFIX

Findings from a hostile review (2026-12-08, `meta/muse-ember`) that were checked
and deliberately left as they are, with the reason. A fixed finding is not
listed; it has a test in `cmd/agent-desk/review_fixes_test.go` or
`tools/test_review_fixes.py`.

## Design decisions

- **Auth and `-strict` are opt-in (review C1, C2).** The desk binds loopback and
  trusts whoever can reach it, unless started with a token or `-strict`.
  `-strict` is the production switch: it refuses to run a job without bwrap and
  per-job limits. Enclave runs `-strict` behind a broker that signs every job.
  Making either the default would break the single-user, run-it-and-try-it
  path this repo is for. The startup posture report says which guards are on.
- **`mcp-probe`, `browserbox`, `network-audit` are privileged by design (C5, C6, C7).**
  Probing an MCP server needs to launch it, `browserbox` drives the operator's
  own browser, and `network-audit` scans a network. They are examples of what a
  contract can describe, not safe-by-default tools. Load only the tools you
  want (`-tools`); Enclave loads none of them. Still fixed: `network-audit`
  no longer builds the whole host list of a large subnet.
- **`system-info` still reads files (C4, the part left).** `cat`, `grep` and `ls`
  remain in its allowlist because reading is what it is for; the sandbox decides
  what exists to read. The entries that run other programs (`find`, `awk`, `sed`)
  are gone.
- **`web-scrape` resolves the host twice (C3, the part left).** Redirects are
  now re-validated and the body is capped, but a DNS answer that changes
  between the check and the connect is not pinned. Closing it means connecting
  to the checked IP with the original Host and SNI, which urllib does not do
  cleanly. Tool runs without network access in Enclave.
- **Retention is the operator's job (H7, the part left).** Jobs, workspaces and
  rows are not pruned; the list size is capped at 200. A retention policy would
  have to pick what an audit trail may lose.
- **Integrity pins cover the run script and its interpreter (H6).** Extending
  them to `shim.yaml`, libraries and vendored binaries is wanted but is a
  manifest format change. Until then, keep the tool directory writable only by
  its owner (the desk warns when the run script is not).
- **A cancel during a retry backoff waits out the backoff (H10, the part left).**
  The wait is capped at 5 s and the cancel is honoured right after it.
- **Seccomp probe (H8) and multi-desk Postgres snapshots (H11)** are open: the
  first needs a probe that makes a denied syscall under bwrap, the second a
  versioned read path. Neither affects a single desk on SQLite.

## Reviewed but not yet looked at

The review's medium and low findings (M1 to M10 and the low list) were not
checked.
