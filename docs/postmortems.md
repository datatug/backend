# AI Postmortems

Postmortems are canonical Work items (`type: postmortem`) linked to a same-project Incident or Detective Case (`type: case`). Existing Work identity, owner, assignment, due date, comments/activity, permissions and Context Bag remain authoritative. The reviewed specification lives in `datatug/backstage/spec/features/ai-postmortems/README.md`.

## Host setup

Compose `api4datatug.RouteOptions.Postmortems` with `PostmortemRouteOptions{Service,AIProvider}`. The service is `facade4datatug.PostmortemService{Work,Email,PublicBaseURL,Promote}`. Work must be the final composed session-context Work service using the same DALGO mount. Inject the existing authenticated cloud provider factory; the backend does not claim frontend BYOK support. `NewNativePostmortemPromoter(detective,cloudWatch)` delegates catalog writes to existing Query, Detective Check and Watch authorities. Watch saving always forces `Lifecycle: paused` and `Enabled: false`; activation remains a separate Watch action.

The email port is `PostmortemEmailSender.Send(context.Context,PostmortemEmailMessage)(providerID,error)`. Inject an existing email client adapter. PublicBaseURL is trusted host configuration and must be an HTTPS application origin. A development mailbox and deterministic LLM belong at these seams; they do not prove real-provider delivery.

## HTTP contract

Authenticated routes use Firebase identity and current reciprocal project membership:

* `GET /v0/datatug/postmortems/item?spaceID=S&projectID=P&id=W` returns `{work,report,capabilities,publications,links,promotionState,promotionProposalId}`. `report.draft` has `sections` and `recommendations`.
* `GET /v0/datatug/postmortems/evidence` with the same query returns `{evidence:[...]}`.
* `GET /v0/datatug/postmortems/revisions` with the same query returns immutable report revisions.
* `POST /v0/datatug/postmortems/generate` accepts scoped `PostmortemAction` identity/version/operation fields and returns `{candidate}`. `apply-generation` explicitly records its draft.
* `POST /v0/datatug/postmortems/actions` accepts `{spaceID,projectID,itemId,expectedVersion,operationId,action,...}`. Commands: save, submit, approve, close, reopen, proposal-decision, adjust-proposal, publish, create-link, revoke-link, send-email, promote, reuse, cancel-promotion.
* `GET /v0/datatug/postmortems/shared` accepts only `Authorization: Bearer <share-token>`, skips Firebase authentication, rejects query parameters, and returns the reviewed public projection. Tokens never travel in request URLs.

Create the canonical item through `POST /v0/datatug/work/actions` with `action:create`, `draft.type:postmortem`, `parentId`, `parentVersion`, `inheritance:snapshot|follow-parent`. `earlyDraft:true` explicitly permits an unfinished parent. Normal Work transitions cannot bypass report approval.

Allowed section names: executive-summary, scope-impact, timeline, detection, investigation, root-cause, contributing-factors, resolution, verification, lessons-learned, preventive-actions, open-questions, evidence. Each section has text, classification (`fact|hypothesis|unknown`) and evidenceIds. Facts use extractive excerpts of safe evidence summaries; a valid citation ID alone does not substantiate arbitrary prose.

Embedded recommendations wrap unchanged native `datatug.QueryDefWithFolderPath`, `detective.Check`, or `watch.Definition` JSON in `dto`. Their stable wrapper includes ID/revision/state, evidenceIds, dependencies, rationale, decisions and optional target/save state. Dependencies map native IDs to exact embedded proposal revisions. Approve/Adjust/Reject/Ignore never write a catalog. Save (`promote`) requires explicit human action, dependencies already saved/reused, current authority and native admission. A separate `reuse` command supplies a scoped target and targetVersion.

## Publication and delivery

Only assignment managers may approve, publish, manage links or send email. Approving a revision does not publish it. Publishing requires the exact approved digest, an allowlisted projection and explicit preview acknowledgment. Public projections contain only reviewed sections, safe citation labels and proposal summaries, never lazy source/context expansion. Later draft edits cannot change a published snapshot.

Share tokens contain 256 random bits plus encoded scope routing. Only a hash is persisted. Public reads also require the project/report to exist and the immutable projection digest to match. Tokens are returned once on link creation, default to 7 days and expire within 30 days. The application receives `/postmortems/shared#token=<encoded-token>`, strips the fragment into memory, then sends the token header. Revoke blocks every subsequent API read; already copied content cannot be recalled.

Email requires explicit confirmed recipients and the in-memory token. The server checks the active token/publication association, caps ten recipients and ten sends/report/day, and persists only recipient/token hashes and delivery metadata. It creates a durable intent before sending outside transactions. An ambiguous result remains unknown and is never automatically resent. Replaying a successful operation returns its stored state. A new confirmed operation can still duplicate an earlier ambiguously delivered message; the UI must disclose that uncertainty.

Promotion uses a durable intent and deterministic native operation IDs. Unknown outcome can be retried explicitly against native receipts; no background promotion occurs. Per-actor operation outcomes are retained separately from the current Work lock; a canceled old operation cannot overwrite a replacement lock. A pending operation blocks report mutations; an owner may cancel-promotion to release that local lock while retaining unknown outcome metadata. Cancellation cannot undo an already accepted native catalog save.

## Persistence and migration

No existing Work records are rewritten. New Work type payload and server-private `postmortem*` collections are additive under the existing Space/project operational namespace. Report revisions reference separate proposal/evidence documents, each below 200 KiB. The original document limit remains 256 KiB. There are at most 13 sections, 48 KiB report text, 100 evidence summaries, 20 recommendations, 50 report revisions and 20 publications. Existing project export/deletion tooling must include every new collection; revoke links before deletion. Do not claim export/import acceptance until that host path is exercised.

Evidence is bounded source Work metadata/activity and authorized persisted Case/Incident CheckRun records. Every source includes a visible limitation marker explaining that projected/bounded history is incomplete; a separate marker identifies the 30-run cap when reached. Absence of evidence never proves absence of an event. Freeform comments, title/closure notes, raw result rows and Context Bag values are excluded by default. CheckRun provider evidence rechecks its executed definition graph against current source/publication authority; revoked sources yield an unavailable citation without Check/environment/outcome details. Ordinary expiring query snapshots are not restored from fingerprints. Captured source revisions/digests are checked again when applying generation, submitting and approving. Missing providers leave manual authoring available. Generation uses a 60-second deadline, 32 KiB evidence and 64 KiB output/candidate budgets.

## Validation commands

During coordinated development, the CLI native validator export is linked only using a temporary modfile; do not commit machine-specific replacements:

```
wb run -- go test -mod=mod -modfile=/private/tmp/postmortem-backend.mod ./models4datatug ./facade4datatug ./api4datatug -run 'TestWork|TestPostmortem' -count=1
```

Focused tests exercise canonical creation, immutable revisions, stale edits, schema/citation rejection, approval, publication/token revocation, email replay, callback transaction retries and unknown-delivery behavior. Browser and real-provider evidence is recorded separately by the integration owner.

## Source acceptance matrix

These are the original eighteen requested scenarios. Unit evidence is partial support, not an end-to-end PASS. The integration owner must replace BLOCKED with executed browser receipts before completion.

| Scenario | Status | Current evidence / remaining gate |
|---|---|---|
| 1 Incident origin, Work/My Work | BLOCKED | Canonical unit fixture; real Incident browser journey pending |
| 2 Case origin without Incident | BLOCKED | TestPostmortemCanonicalRevisionApprovalAndConflict; browser pending |
| 3 inherited/enriched/propagated Context Bag | BLOCKED | Existing TestWork suite; Postmortem browser pending |
| 4 persisted evidence and citations | BLOCKED | Native metadata/run collector; browser/source navigation pending |
| 5 edit/regenerate/audit | BLOCKED | Immutable revision/stale tests; provider/browser pending |
| 6 reviewer authorization | BLOCKED | Existing Work authority reused; two-principal browser pending |
| 7 immutable approved publication | BLOCKED | Publication unit test; browser pending |
| 8 controlled link expiry/revoke/privacy | BLOCKED | Token/revoke unit test; expiry/browser/privacy review pending |
| 9 email confirmation/outcomes/idempotency | BLOCKED | Replay/ambiguity/transaction retry units; mailbox/browser pending |
| 10 proposed Check/Watch remain inert | BLOCKED | Distinct proposal actions/native paused saving; browser pending |
| 11 Adjust/Reject/Ignore persistence | BLOCKED | Decision implementation; browser pending |
| 12 explicit native create/reuse/provenance | BLOCKED | Existing authorities composed; full promotion browser pending |
| 13 duplicate/race effects | BLOCKED | Operation receipts and email retry units; cross-session acceptance pending |
| 14 assignment/notifications/My Work | BLOCKED | Existing Work metadata reused; notification/browser pending |
| 15 missing evidence/provider/coordinator failures | BLOCKED | Bounded error handling; integration failures pending |
| 16 existing workflows regressions | BLOCKED | Focused TestWork regression command; combined browser pending |
| 17 project/user/share isolation | BLOCKED | Native authorization composed; two-project browser pending |
| 18 two-session edit/approval races | BLOCKED | Stale version unit; concurrent browser pending |

## Northwind epilogue

Continue the existing order 11045 investigation and completed Case, preserving actual retained Check outcomes and resolution uncertainty. Create a child Postmortem, generate/apply a candidate, review embedded native query/Check/Watch proposals without catalog writes, approve an exact revision, preview/publish, open/revoke a controlled link and confirm email. Save approved prerequisites explicitly before a dependent Check/Watch; verify the Watch stays paused. Fixture AI and mailbox evidence must be labelled deterministic doubles, with real AI/email verification reported independently.
