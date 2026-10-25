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

There is at most one postmortem per Incident or Case. A second create against the same parent is refused with a conflict; reopen or amend the existing report instead. Reports written before the reference index existed are reconciled lazily: reads derive the reference from the canonical parent link (newest report wins if legacy duplicates exist), and the first postmortem write creates the index document. No collection scan or backfill migration is required. While a postmortem exists, its parent is never rewritten: the presence and review state live in a server-private `workPostmortemRefs` document keyed by the parent ID, written in the same transaction as every postmortem item write (including a promotion that returns an approved item to draft). The parent item is therefore byte-stable, so a submitted report's evidence (which includes the parent Work item) stays valid across its own review transitions. The ref state is one of `draft`, `in_review`, `approved`, `closed` or `published`; `published` outranks `closed` while any publication exists.

The Work list projects the ref onto the parent item as `item.postmortemRef = {id,parentId,state,updatedAt}` and exposes two filters: `parent=<work-id>` returns that item's direct children, and `postmortem=none|any|draft|in_review|approved|closed|published` matches Incident/Case items by their attached postmortem (the filter never matches the postmortem item itself). `GET /v0/datatug/work/items` also returns `parentBriefs` for the returned page, so a postmortem row can name its parent without another read.

Allowed section names: executive-summary, scope-impact, timeline, detection, investigation, root-cause, contributing-factors, resolution, verification, lessons-learned, preventive-actions, open-questions, evidence. Each section has text, classification (`fact|hypothesis|unknown`) and evidenceIds. Facts use extractive excerpts of safe evidence summaries; a valid citation ID alone does not substantiate arbitrary prose.

Embedded recommendations wrap unchanged native `datatug.QueryDefWithFolderPath`, `detective.Check`, or `watch.Definition` JSON in `dto`. Their stable wrapper includes ID/revision/state, evidenceIds, dependencies, rationale, decisions and optional target/save state. Dependencies map native IDs to exact embedded proposal revisions. Approve/Adjust/Reject/Ignore never write a catalog. Save (`promote`) requires explicit human action, dependencies already saved/reused, current authority and native admission. A separate `reuse` command supplies a scoped target and targetVersion.

## Publication and delivery

Only assignment managers may approve, publish, manage links or send email. Approving a revision does not publish it. Publishing requires the exact approved digest, an allowlisted projection and explicit preview acknowledgment. Public projections contain only reviewed sections, safe citation labels and proposal summaries, never lazy source/context expansion. Later draft edits cannot change a published snapshot.

Share tokens contain 256 random bits plus encoded scope routing. Only a hash is persisted. Public reads also require the project/report to exist and the immutable projection digest to match. Tokens are returned once on link creation, default to 7 days and expire within 30 days. The application receives `/postmortems/shared#token=<encoded-token>`, strips the fragment into memory, then sends the token header. Revoke blocks every subsequent API read; already copied content cannot be recalled.

Email requires explicit confirmed recipients and the in-memory token. The server checks the active token/publication association, caps ten recipients and ten sends/report/day, and persists only recipient/token hashes and delivery metadata. It creates a durable intent before sending outside transactions. An ambiguous result remains unknown and is never automatically resent. Replaying a successful operation returns its stored state. A new confirmed operation can still duplicate an earlier ambiguously delivered message; the UI must disclose that uncertainty.

Promotion uses a durable intent and deterministic native operation IDs. Unknown outcome can be retried explicitly against native receipts; no background promotion occurs. Per-actor operation outcomes are retained separately from the current Work lock; a canceled old operation cannot overwrite a replacement lock. A pending operation blocks report mutations; an owner may cancel-promotion to release that local lock while retaining unknown outcome metadata. Cancellation cannot undo an already accepted native catalog save.

## Persistence and migration

No existing Work records are rewritten. New Work type payload and server-private `postmortem*` collections (including `workPostmortemRefs`) are additive under the existing Space/project operational namespace. `workPostmortemRefs` holds one small document per parent with a postmortem; the Work list reads it once per page and never requires a per-row lookup. Report revisions reference separate proposal/evidence documents, each below 200 KiB. The original document limit remains 256 KiB. There are at most 13 sections, 48 KiB report text, 100 evidence summaries, 20 recommendations, 50 report revisions and 20 publications. Existing project export/deletion tooling must include every new collection; revoke links before deletion. Do not claim export/import acceptance until that host path is exercised.

Evidence is bounded source Work metadata/activity and authorized persisted Case/Incident CheckRun records. Every source includes a visible limitation marker explaining that projected/bounded history is incomplete; a separate marker identifies the 30-run cap when reached. Absence of evidence never proves absence of an event. Freeform comments, title/closure notes, raw result rows and Context Bag values are excluded by default. CheckRun provider evidence rechecks its executed definition graph against current source/publication authority; revoked sources yield an unavailable citation without Check/environment/outcome details. Ordinary expiring query snapshots are not restored from fingerprints. Captured source revisions/digests are checked again when applying generation, submitting and approving. Missing providers leave manual authoring available. Generation uses a 60-second deadline, 32 KiB evidence and 64 KiB output/candidate budgets.

## Validation commands

During coordinated development, the CLI native validator export is linked only using a temporary modfile; do not commit machine-specific replacements:

```
wb run -- go test -mod=mod -modfile=/private/tmp/postmortem-backend.mod ./models4datatug ./facade4datatug ./api4datatug -run 'TestWork|TestPostmortem' -count=1
```

Focused tests exercise canonical creation, immutable revisions, stale edits, schema/citation rejection, approval, publication/token revocation, email replay, callback transaction retries and unknown-delivery behavior. Browser and real-provider evidence is recorded separately by the integration owner.

## Source acceptance matrix

These are the original eighteen requested scenarios. A combined local candidate
(backend `8774440`, application runtime `3ba7d7d`, test source `dcc062a8`) now
executes the Postmortem and existing Work browser suites against real
authenticated handlers, an isolated Auth emulator, an isolated Firestore
emulator and the production HTTP routes: 12 Postmortem journeys pass and the two
existing Work journeys pass (one Watch-bridge journey is skipped without a real
bridge and is not counted). AI is a deterministic integration double and email a
private local mailbox, so PASS (local) never means real model quality or SES
delivery. Production deployment, live AI/email and the remaining rows are still
delivery gates.

| Scenario | Status | Current evidence / remaining gate |
|---|---|---|
| 1 Incident origin, Work/My Work | PASS (local) | Origins browser journey from a persisted Northwind order 11045 Incident; real handlers |
| 2 Case origin without Incident | PASS (local) | Persisted Case to Postmortem publication journey |
| 3 inherited/enriched/propagated Context Bag | PASS (local) | Origins journey: inherited order context, local enrichment, explicit parent refresh and selected propagation |
| 4 persisted evidence and citations | PASS (local) | Origins/postmortem journeys render retained Check evidence and citation links; arbitrary prose still needs a citation |
| 5 edit/regenerate/audit | PASS (local, deterministic AI) | Generate preview and explicit apply, immutable revisions and stale edit handling; real model quality not verified |
| 6 reviewer authorization | PASS (local) | Viewer denial through the real API and UI; Bob assignment/My Work; two-principal browser exercise |
| 7 immutable approved publication | PASS (local) | Exact-digest approval then publication; unapproved publication and link creation refused |
| 8 controlled link expiry/revoke/privacy | PASS (local, injected clock) | Expiry uses the documented injected +8-day clock with a 20-day positive control, not wall-clock passage; revoke and fresh-recipient reads covered |
| 9 email confirmation/outcomes/idempotency | PARTIAL | Local mailbox, unknown delivery, fault reset and replay covered; real SMTP/SES mailbox delivery not verified and no external recipient authorized |
| 10 proposed Check/Watch remain inert | PASS (local) | Generation/approval create no catalog artifact; explicit native saves verified separately, including a paused, disabled Watch |
| 11 Adjust/Reject/Ignore persistence | PARTIAL | Recommendation decisions and race handling exercised; full Adjust/Reject/Ignore browser coverage still to be recorded |
| 12 explicit native create/reuse/provenance | PARTIAL | Query promotion replay and provenance verified; native Check/Watch reuse browser journey remains the documented gap |
| 13 duplicate/race effects | PASS (local) | Same-operation replay produces one save, publication, link and email effect |
| 14 assignment/notifications/My Work | PASS (local) | Assigning Bob puts the Postmortem in Bob My Work; notification provider delivery is separate (row 9) |
| 15 missing evidence/provider/coordinator failures | PASS (local) | AI unavailability preserves the manual report; host mailbox fault reported truthfully and cleared after reset |
| 16 existing workflows regressions | PASS (local) | Existing Work browser journeys pass against the combined candidate; the optional Watch bridge journey is skipped without a real bridge |
| 17 project/user/share isolation | PARTIAL | Viewer/principal isolation and public share-token reads covered in one project; cross-project browser isolation not recorded |
| 18 two-session edit/approval races | PASS (local) | Two independent editors keep a stale draft until explicit reload; concurrent approval yields one audit record and stale feedback |
## Northwind epilogue

Continue the existing order 11045 investigation and completed Case, preserving actual retained Check outcomes and resolution uncertainty. Create a child Postmortem, generate/apply a candidate, review embedded native query/Check/Watch proposals without catalog writes, approve an exact revision, preview/publish, open/revoke a controlled link and confirm email. Save approved prerequisites explicitly before a dependent Check/Watch; verify the Watch stays paused. Fixture AI and mailbox evidence must be labelled deterministic doubles, with real AI/email verification reported independently.
