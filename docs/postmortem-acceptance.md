# Postmortem acceptance evidence

This ledger distinguishes executed local application journeys from production
delivery. The combined local candidate is now fully exercised; deployment and
live AI/email verification remain pending.

## Executed browser journeys

The application used actual authenticated backend handlers and DALGO persistence,
with an isolated Firebase Auth emulator on 9099 and Firestore emulator on 8182.
The existing local Firestore service on 8180 was preserved. The AI provider was a
deterministic integration double; email used a private local mailbox. These runs
do not establish real model quality, SES delivery or production availability.

| Checkpoint | Exact inputs | Result |
|---|---|---|
| Publication journey | Apps `7954e9c4`; backend `6e7bc65f4178a027d4e6997d32b07bb32db27f71`; fixture `ce9e566` | Two browser tests passed in 7.3 seconds; zero escaped requests |
| Origins, context and concurrent editors | Test source `003a51ee9cb113230d72b2c735cd95860ac36c99`; runtime build `bb44ae5` | Two browser tests passed in 12.2 seconds; TypeScript and lint passed |
| Combined Postmortem + Work candidate | Backend `8774440`; application runtime `3ba7d7d`; test source `dcc062a8` | 12 Postmortem journeys passed in 31.9s and 2 existing Work journeys passed in 33.6s; 1 Watch-bridge journey skipped without `DATATUG_WORK_WATCH_CONFIG` (not counted) |

The first checkpoint exercised a persisted Northwind order 11045 Case and retained
Check evidence; report editing, generation preview and explicit application;
citations; proposal decisions; exact approval and immutable publication; link
creation; confirmed local email; fresh recipient reads; draft changes after
publication; and revocation. Native catalog reads verified that generating and
approving proposals created no query, Check or Watch. Explicit native saves were
then verified separately, including a paused, disabled Watch.

Recipient checks used fresh document navigations and actual shared-API responses,
so a same-document fragment change or the HTML document response could not stand
in for a new authorized read. Screenshots covered desktop and 375-pixel mobile
viewports in light and dark modes. Computed text contrast was at least 4.5:1 and
horizontal overflow checks passed. Token-bearing controls were masked in
screenshots. An independent visual review found no remaining issues in the
captured private, public and revoked states.

The second checkpoint exercised Incident and Case relationships, Work/My Work
filtering, inherited order context, local enrichment, explicit parent refresh and
selected propagation. Two independent browser contexts edited the same report:
the second save received a stale-version conflict and preserved its unsaved
text; explicit reload then obtained the first editor's saved revision. Viewer
approval denial was checked through the actual API; this is not a second-role
browser acceptance claim.

Private local receipts and masked screenshots are retained under
`.wb/runtime/datatug-ai-postmortems/acceptance-7954e9c/` and
`acceptance-origins-003a51ee/`. The latter test source has SHA-256
`89b7c0d8c15caad82978d5eb5d372179d484a3d1d645fe04c19aefe229c0b99b`.
These machine-local artifacts are not embedded in a public report.

## Combined candidate checkpoint

The combined run used the same isolated emulators (Auth 9099, Firestore 8182
with `firestore.e2e.rules`, demo project `demo-local-sneat-app`) and the
production HTTP handlers. It covered the Northwind order 11045 Incident origin
and a persisted Case origin, retained Check evidence and citations, generation
preview plus explicit apply, recommendation approval/race handling, exact
approval and immutable publication, controlled links with injected-clock expiry
and revocation, viewer denial through the real API and UI, replay idempotency,
host-mailbox failure reporting and reset, and the existing Work journeys.

The email port was a private local mailbox and the AI provider the
deterministic integration provider; neither proves real model quality or SES
delivery. Three browser assertions were corrected before this checkpoint
(textarea/section selection and role=status strict-mode collisions); no product
check was weakened. The combined browser host itself needed a test-only fix:
the future-clock fixture must share the exact mounted database port.

## Remaining delivery gates

The combined candidate browser suites have now run (above). Still required:
independent final code and security reviews at the exact landing head; exact-head
CI; merge and release of backend, cloud and application; deployment; and
authenticated live generation, publication, controlled sharing, revocation and
authorized email delivery against the deployed revision. Native Check/Watch
reuse in a browser and real SMTP/SES delivery remain open gaps.

Authorization, cross-project isolation, expiry, native reuse, ambiguous effects,
fault recovery and approval races also have focused domain/HTTP tests. Those
tests complement browser evidence and must not be relabelled as live journeys.
The source acceptance matrix in `postmortems.md` remains the delivery checklist
until the final receipts replace its pending entries.
