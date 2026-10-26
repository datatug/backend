---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: GitHub training copy contract (P1)

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/training-copy-github?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/training-copy-github?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/training-copy-github?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/training-copy-github?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Draft native backend contract for GitHub training copies: closed wire, the owner's full five-field declaring reference plus `TrainingCopyOrigin`, source-versus-destination separation, a version-3 create expectation, authoritative admission, coherent snapshot/index/issuance storage and observable refusal and concurrency behaviour. This stage creates no runtime behaviour; it fixes the decisions an implementer would otherwise invent, so a later Plan and implementation can be reviewed against testable requirements.

The contract preserves the existing creation route and version-2 request bytes. It adds one optional versioned create field, three future routes, one immutable provenance adjunct and one global server-only index partition under the approved `ext` root. Space/local copies, the Apps continuation/switcher and the integrated browser/provider journeys remain mandatory later phases and are unavailable until those phases land.

This Draft is not approval of its newly drafted wire, storage, identity or lifetime choices. It is specification-only. The owner companion `datatug/backstage` contract remains normative, and the product Feature ACs remain authoritative over every engineering default below.

## Problem

The product owner contract requires a signed-in visitor to explicitly copy original pinned project A into a separately authorized destination B, complete the existing setup/merge flow, genuinely enter eligible B, and later enumerate same-origin readable-and-writable ready copies or reopen one. A and B may live in different repositories, folders, branches and heads. The backend today can create a paid Space-owned GitHub project and reconcile its setup PR, but it has no way to enumerate same-origin copies, no idempotent notion of "this navigation was opened", and no create-time evidence that distinguishes two identical source bodies with different transport selections. The existing pending-setup query is actor-filtered recovery metadata capped at 50; the capabilities route is a per-project probe; neither is an exhaustive, authorized enumeration.

Without a concrete native contract, an implementer must invent wire strictness, project identity under repository rename, a cross-Space ordering counter, snapshot accounting and revision, token lifetime and clock recovery. Those are exactly the places where a plausible implementation would silently leak a foreign actor's copy, list a lapsed payer, double-count one navigation, or claim completeness it does not have.

## Scope and Phase Allocation

- **P1 (this feature)** — GitHub source/destination wire, owner `TrainingCopyProjectRef` and `TrainingCopyOrigin`, create expectation, coherent storage/snapshots/issuance, copy rules, refusal semantics. Drafted here; no runtime behaviour.
- **P2** — Apps genuine source/access continuation, issued-open lifecycle, switcher pagination and B/C journey proof. Retained and mandatory; explicitly unavailable until P2 lands.
- **P3** — Safe larger copy and additional source shapes. Retained and mandatory; explicitly unavailable.
- **P4** — Space copy. Retained and mandatory; explicitly unavailable.
- **P5** — Local copy. Retained and mandatory; explicitly unavailable.
- **P6** — Integrated browser/provider acceptance. Retained and mandatory; explicitly unavailable.

P1 is not a complete GitHub-only Feature claim. A reviewer must not read this artifact as "the training-copy product is done". No cohort, result, export or email functionality is introduced by any phase described here.

## Evidence Base

This section records what was inspected, at which exact revisions. It is source observation, not acceptance evidence: acceptance is the `## Acceptance Criteria` section.

**Backend.** `datatug/backend` at `6d6ef3f090cb36220332a88614161cb04a7f14ce` (the assigned worktree's base). The worktree HEAD adds only the six documentation files of this Draft; no native source differs from the base. Repository instructions were rechecked: this checkout has no root `AGENTS.md` or `CLAUDE.md`. All source paths below are relative to this revision unless a newer pinned module is named.

**Cloud.** `datatug/datatug-cloud` at `ecf7d282d835ccd71be6ed033357d64acfb3f02e`. Read-only reference. `internal/datatug/project_routes.go:28` and `:34` compose the paid project service; `:50` keeps domain state and algorithms in the backend.

**Core.** The brief's anchor `7dc8202859c357488d12b119e63239bbf1263f75` exists in the local clone. The clone's current `main` is `30d63d2d21a4514e8d942aad975297883e260fb3` ("feat(walkthrough): admit narrative catalogues and reference closure"), which is newer and touches `pkg/walkthrough`. Anchors never override accepted newer state; the only Core facts this contract depends on are `pkg/dto/project_ref.go:6` (two-field `ProjectRef`) and `pkg/dto/environment_state.go:6` (`EnvironmentScope` with `*string` presence fields and a canonical array digest), which are unchanged by that newer work.

**Normative owner text — read and hash-verified.** `datatug/backstage` object `0950eed8639f88066b742f58b281da01817cfff4`, `spec/features/project-walkthroughs/training-copy-contract.md`, SHA-256 `99375753c1e1c870609189b658732e5b18bc4b3559d292b3c9646c5c9871736c`; the read-only export `/private/tmp/replay-training-copy-owner-0950.md` has the identical hash. The owning repository is `datatug/backstage`, not `sneat-co/backstage`; the earlier r1 provenance searched the wrong repository and its global-absence claim is withdrawn. The owner contract is the normative companion to the project-walkthroughs Feature. Its `TC-AC` obligations are mapped below and are not replaced by this Draft.

**Approved roots.** `sneat-go-core@v0.71.12-0.20261025214652-ce7b9b5224b8` (the version pinned by `go.mod:27`), `firestorepolicy/root-collections.json`: `approvedRoots` includes `ext`, `spaces`, `users`; `legacyRoots` includes `datatugGithubProjectLocators` and `datatugGithubProjectCreateOperations`. The global `ext/datatug` key is already used by accepted Main code (`infrastructureroots/monitor.go:146`, `facade4datatug/watch_events.go:471`); no new root is needed.

**Root-cutover parent is accepted Main.** At this r2 repair, `origin/main` at `196d98df873ce3bf7497a7f887ca517dbff75f96` is the merge of the parent-owned `integration/firestore-root-cutover` lane and exposes `models4datatug.GlobalExtensionKey()` in `models4datatug/global_extension.go`. This Draft does not modify or widen that API. This feature proposes exactly one new owner factory, `TrainingCopyGlobalKey()`, returning `ext/datatug`; because the parent API is accepted, that factory MUST delegate to `GlobalExtensionKey()` and define no second key. Before implementation, the exact accepted landing/API is still revalidated. The earlier unlanded WIP file is not imported or copied, and no unlanded factory support is assumed.

**Owner `TC-AC` cross-check.** Every owner engineering obligation is mapped to a concrete requirement/AC here; P2–P6 obligations are marked as later scope, not claimed by P1.

| Owner `TC-AC` | This artifact | Phase |
|---|---|---|
| `project-ref-validation` | `REQ: canonical-identity`; refs example `projectRef`; `AC: identity-rename-alias`, `AC: decoding-strictness` | P1 |
| `canonical-origin-equality` | `REQ: canonical-identity`; `AC: identity-rename-alias`, `AC: create-expectation-compat` | P1 |
| `server-recorded-provenance` | `REQ: create-expectation`, `REQ: authority-seams`; `AC: create-expectation-compat` | P1 |
| `ready-requires-live-authorization` | `REQ: authority-seams`, `REQ: wire-list`; `AC: authority-split`, `AC: list-enumeration` | P1 |
| `list-outcomes-and-authorization` | `REQ: wire-list`; `AC: list-refusal-nondisclosure` | P1 |
| `snapshot-pagination-stability` | `REQ: wire-list`, `REQ: candidate-discovery`, `REQ: snapshot-budgets`; `AC: list-enumeration` | P1 |
| `snapshot-resource-bounds` | `REQ: snapshot-budgets`; `AC: snapshot-budget-reclaim` | P1 |
| `open-idempotency-and-original-sequence` | `REQ: wire-record-opened`; `AC: record-order-idempotency` | P1 |
| `open-id-issuance-and-expiry` | `REQ: issuance-time`; `AC: token-expiry-epoch` | P1 |
| `genuine-reopen-and-ordering` | `REQ: wire-record-opened`, `REQ: issuance-time`; `AC: record-order-idempotency` | P1 |
| `open-revalidation-and-conflicts` | `REQ: wire-record-opened`; `AC: record-order-idempotency`, `AC: token-expiry-epoch` | P1 |
| `sequence-monotonic-concurrency` | `REQ: issuance-time`; `AC: record-order-idempotency` | P1 |
| `selection-and-continuation-boundaries` | `REQ: phase-allocation`; `AC: phased-scope` | P2 |
| `copy-credentials-and-budgets` | `REQ: copy-rules`; `AC: copy-allowlist` | P1/P3 |
| `store-row-coverage` | `REQ: phase-allocation`; `AC: phased-scope` | P1/P4/P5/P6 |
| `demo-continuation-preserved` | `REQ: phase-allocation`; `AC: phased-scope` | P2/P6 |

**Alternatives and reuse evidence** are recorded inside each requirement rather than in a separate list, so that every decision keeps its rationale next to the mechanism it justifies.

**Contract examples.** Four versioned example documents sit directly in this feature directory: `contract-v1-refs.example.json` (valid and adversarial refs, full-origin equality and create expectations), `contract-v1-wire.example.json` (closed list/open/record bodies, including zero-item continuation, exclusions and exhausted cases), `contract-v1-digest-vectors.json` (the unchanged version-2 bytes and digests, the same-source version-2 arithmetic fixture, both cross-repository version-3 expectations and the derived keys) and `contract-v1-CHECKSUMS` (their SHA-256). The digest vectors were produced by a private throwaway Go probe that calls the actual unchanged `models4datatug.GitHubSharedProjectCreateDigest`, then independently re-verified from the written files with Python SHA-256. They are examples, not executable fixtures and not implementation.

## Behavior

### Wire

All three routes below are **future** and unmounted at this revision. They are additive to `api4datatug/routes.go`; no existing route changes path, verb, status or body. The existing mounts at `api4datatug/routes.go:28`, `:83`, `:84`, `:92` and `:93` keep their exact contracts.

Common transport rules, stated once:

- Identity comes only from the host's verified request context (`ctx.User().GetUserID()` through the existing `verify` chain). No body or query field may supply, select or override the actor. A body carrying an actor-like field is an unknown field and is rejected.
- Every response sets `Cache-Control: no-store` and `Content-Type: application/json`.
- Bodies are one JSON object, valid UTF-8, at most 7 KiB (the existing `verify.DefaultJsonWithAuthRequired` maximum, `sneat-go-core@v0.71.12-0.20261025214652-ce7b9b5224b8/apicore/verify/constants.go:10`). Unknown fields, explicit `null` values and duplicate decoded names are rejected before any storage or provider effect. "Duplicate decoded name" is case-insensitive, because Go's decoder matches fields case-insensitively; the existing create decoder already scans raw members for the `operationId`/`operationID` alias at `api4datatug/http_github_project_create.go:173` and the same raw scan is extended rather than replaced.
- Terminal failure outcomes use the existing error envelope `{"error":{"code":"<code>"}}` (`api4datatug/http_shared_project_create.go:88`) and carry no items, cursor, count, completeness or identifier.
- Success bodies use the discriminated shapes below. No shape has a `title`, a candidate count, a total, a has-more boolean or a server timestamp field.
- `json(x)` in every formula below means the compact UTF-8 JSON encoding with Go `encoding/json` semantics for that value: struct field order, decimal integers, a `nil` pointer as `null`, and no insignificant whitespace. Identifier validators exclude characters whose escaping could make two semantically equal values encode differently. This is the same construction the existing digests use (`models4datatug/shared_project.go:66`, `:119`).
- The semantic owner outcome names are `ok`, `empty`, `unauthorized`, `unsupported-store`, `unsupported-provenance`, `listing-limit`, `restart-required`, `transient`, `opened`, `not-eligible`, `conflict`, `expired-operation`, `invalid-operation`, `exhausted` and `open_limit`. Wire codes use underscores as shown below; the mapping is one-to-one and closed. `open_limit` is the bounded issuance-budget refusal; `exhausted` is the sequence-space refusal required by the owner's no-reset invariant.

#### REQ: wire-list

**Decision.** Add `POST /v0/datatug/projects/training_copies/list`, facade `ListTrainingCopies`, contract type `TrainingCopyListRequest` / `TrainingCopyListResponse`.

Request is exactly `{"declaringProject": <TrainingCopyProjectRef>, "cursor"?: <string>}`. The declaring ref is normalized exactly once through `REQ: canonical-identity` before any read; a ref that cannot be normalized is `invalid` (a malformed ref) or `unsupported_provenance` (a readable project whose canonical address cannot be verified). `cursor` is at most 1024 bytes; an unknown, malformed, foreign, expired or generation-mismatched cursor is a refusal, never a fresh first page.

Success is HTTP 200 with one of exactly these envelope shapes:

```json
{"outcome":"ok","items":[<item>,...],"completeness":"complete","nextCursor":"<cursor>"}
{"outcome":"ok","items":[<item>,...],"completeness":"provenance-exclusions","nextCursor":"<cursor>"}
{"outcome":"ok","items":[<item>,...],"completeness":"complete"}
{"outcome":"ok","items":[<item>,...],"completeness":"provenance-exclusions"}
{"outcome":"ok","items":[],"completeness":"complete","nextCursor":"<cursor>"}
{"outcome":"ok","items":[],"completeness":"provenance-exclusions"}
{"outcome":"empty","items":[],"completeness":"complete"}
```

`<item>` is exactly:

```json
{"destinationProject":<TrainingCopyProjectRef>,"origin":<TrainingCopyOrigin>,"readiness":"ready","openedSequence"?:"<decimal>"}
```

`destinationProject` is the destination's native GitHub address (for P1, `storeId: "github.com"`, canonical `projectId`, optional `projectApi: "cloud"`, exact `branch`) and never carries a `spaceID`; the Space that owns the destination record is internal storage ownership and is not part of the client reference. `origin` is the complete owner object (`declaringProject`, `sourceRevision`, `sourceReceiptRef`) defined in `REQ: canonical-identity`. `readiness` is the closed literal `ready`: copies that are not ready are withheld and never emitted with a different value. `openedSequence`, when present, is a canonical decimal string in `1..9007199254740991` and is the sequence this actor held for that destination **at the enumeration revision**; it is the frozen ordering key of this enumeration, not a live latest-open claim.

Eligibility is checked independently for every offered item, after the snapshot was frozen:

- the destination native status is `merged_ready` and the owner-derived readiness is `ready`;
- the actor can currently read the declaring project's source repository and folder through the native source-read seam; the recorded source revision is provenance and is never rebased to a later revision or presented as current assets;
- the actor can currently read the destination project through `ResolveGitHubProject` and can currently write it through `AuthorizeGitHubProjectWrite` (current paid admission included);
- the copy's sealed provenance is verified (`verified-provenance`, not a guessed legacy default).

A read-only destination is not listed. A lapsed payer is not listed. A candidate that loses any of those checks between pages is withheld without leaking its identity and without shifting another item. A projection or list grants no capability: every target read or mutation reauthorizes natively, and P2 continuation resume and target read must pass the same seams.

Continuation and completeness are independent:

- `nextCursor` is absent if and only if the frozen traversal is exhausted. Cursor exhaustion is not the `completeness` field.
- `completeness` is present exactly when the outcome is `ok` or `empty`; it is absent on every terminal non-ok outcome, including `listing_limit`. It is `complete` only when the admitted enumeration could account for every candidate the owner could discover for this actor; it is `provenance-exclusions` when at least one candidate could not be verified and is not offered. It is a non-identifying flag: no ID, title, count or reason for an excluded candidate.
- A page that examined candidates, emitted nothing because every examined candidate was withheld, and has more frozen candidates left is `ok` with `items: []`, the appropriate `completeness`, and a `nextCursor`. It is a continuation, never terminal.
- `empty` is reserved for a supported, authorized, exhausted traversal that emitted no eligible item anywhere in the snapshot **and** has `completeness: "complete"`. If unverifiable candidates exist and no item was emitted, the body is `ok` with `items: []`, `completeness: "provenance-exclusions"` and no cursor; it is not `empty`.
- A final page that examined the remaining candidates, emitted nothing, and follows earlier pages that did emit stays `ok` with `items: []` and no cursor, because the durable high-water emitted state is non-zero.
- A provider or storage failure while serving a page is the terminal `transient` outcome; the cursor is not consumed and the client may retry the same cursor. A refused candidate is not a failure of the page.

Ordering is descending frozen `openedSequence`, then ascending canonical destination identity. A never-opened eligible clone has no sequence and sorts after every opened clone, in canonical identity order. The canonical identity used for this tie-break is the canonical JSON encoding of the full destination `TrainingCopyProjectRef` (store, project, presence, Space, transport, branch), never a display title or a mutable URL.

Terminal codes and HTTP mapping are closed: `unauthorized` 401 for no authenticated actor, `unauthorized` 403 for an authenticated actor who cannot currently read the declaring project (the same surface as an unresolvable origin), `unsupported_store` 400 for a declaring store other than `github.com`, `unsupported_provenance` 409 when the declaring project's own canonical address cannot be established or verified (never after a failed read-authority check), `listing_limit` 409 for a discovery, count or byte budget refusal, `restart_required` 409 for an expired/reclaimed snapshot, a retired cursor-key epoch or a storage generation no longer accepted, `transient` 503 for provider or storage failure. Foreign-actor requests therefore receive the same 403 surface as a nonexistent origin; provenance-specific codes are reachable only after the declaring-project read check succeeds, so they cannot be used to probe for an origin's existence.

**Rationale and reuse evidence.** The existing pending-setup query is explicitly actor-filtered recovery metadata capped at 50 with `Truncated` (`facade4datatug/github_project_status.go:27`, `:59`, `:116`) and must not be reused as an exhaustive listing. There is no existing listing route to extend: `api4datatug/routes.go:84` is pending-setups and `:92` is a per-project capability probe (`api4datatug/http_github_project_capabilities.go:14`). A POST body is chosen over a GET query because the declaring project is a structured five-field object, not a single path-compatible string, and because the existing codebase validates reserved query parameters strictly (`api4datatug/http_environment_state.go:91`). `ResolveGitHubProject` (`facade4datatug/github_project_access.go:66`) deliberately survives a Pro term while `AuthorizeGitHubProjectWrite` (`:34`) requires a current paid service; the list requires both, which is why a readable-but-unwritable copy is withheld rather than offered. The envelope deliberately omits counts so that a withheld candidate is not disclosed by arithmetic.

**Failure behaviour.** No snapshot is created on a request that fails decoding, authentication or declaring-project read authority (the authority check precedes reservation). A page-level `transient` leaves the snapshot and cursor usable. A cursor for a snapshot that has been reclaimed, whose generation is no longer accepted, or whose HMAC fails returns `restart_required`, never a partial page. A legacy-discovery scan that has not completed returns `listing_limit`, never `empty`.

#### REQ: wire-open-admission

**Decision.** Add `POST /v0/datatug/projects/training_copies/open_admission`, facade `AdmitTrainingCopyOpen`, returning `openOperationId`.

Request is exactly `{"destination": <TrainingCopyProjectRef>, "expectedOrigin": <TrainingCopyOrigin>, "expectedProofRef"?: <string>}`. `expectedProofRef`, when present, is 1..256 bytes of opaque owner evidence and must equal the sealed `sourceReceiptRef` for that destination. `expectedOrigin` is the complete owner object, not a bare project ref. Both expectations are compared input, never authority: the owner compares them with its own recorded origin/receipt and rejects a mismatch; omitting an expectation never means "skip verification" and never means "trust the caller".

Success is HTTP 200 `{"outcome":"admitted","projection":<item>,"openOperationId":"<43 chars>"}`. The projection is the currently reauthorized item, not a stored success flag; its `openedSequence` is the actor's live latest sequence when one exists. `openOperationId` is 43 characters of unpadded base64url (32 random bytes; the same primitive as `githubauth4datatug/provider.go:819` `randomURLToken`).

Refusals are closed: `not_eligible` 409 (destination exists and is readable by the actor but is not a ready, provenance-verified, currently writable training copy), `unauthorized` 403 (the actor cannot currently read the declaring project or cannot currently read the destination), `unsupported_provenance` 409 (the sealed origin does not match the requested destination's provenance, including a legacy or ambiguous receipt), `transient` 503 (provider or storage failure, including unprovable time evidence), and `open_limit` 409 (the actor's live issued-open budget is exhausted).

Admission rechecks the same source-read and destination read/write/readiness/provenance conditions as listing before it issues anything. It also applies the same host-bound database identity, strong server admission-clock, durable cutoff and epoch gate as `record_opened`; an unprovable identity/clock/floor is `transient` and issues nothing. Its issuance decision must commit the advancing cutoff and any denial/failclosed fence before the handle or refusal is returned. It **allocates no order**. It persists one issuance record and increments the actor's issued ordinal. It does not touch the actor's sequence counter, does not create an opened receipt and does not appear in any listing's `openedSequence`.

**Rationale and reuse evidence.** Existing `POST /v0/datatug/projects/capabilities` is a read probe and issues nothing (`api4datatug/http_github_project_capabilities.go:14`); the create operation ID is a creation saga key (`models4datatug/github_project.go:93`) and must never be reused as an open key. Keeping admission order-free is what makes a lost admission response harmless: the client simply calls admission again and the abandoned handle expires without changing any sequence. A hover or prefetch can at worst obtain an unused handle.

**Failure behaviour.** A lost response after a successful admission leaves an issued handle that expires after 24 hours and is reclaimed after its expiry; no order, listing position or sequence changes. Repeating admission for the same navigation yields a new handle because the server cannot distinguish a retry from a new navigation; that is safe precisely because admission is order-free. Only `record_opened` changes observable order, and only for a genuine later entry proven by P2.

#### REQ: wire-record-opened

**Decision.** Add `POST /v0/datatug/projects/training_copies/record_opened`, facade `RecordTrainingCopyOpened`.

Request is exactly `{"openOperationId": <string>, "destination": <TrainingCopyProjectRef>, "expectedOrigin": <TrainingCopyOrigin>, "expectedProofRef"?: <string>}`.

Success responses are exactly:

```json
{"outcome":"opened","sequence":"<decimal>","projection":<item>}
{"outcome":"not_eligible","sequence":"<decimal>"}
```

The second body is permitted only when a same-actor, same-payload, same-handle receipt already exists: it reports the original sequence for a copy that was opened and has since lost eligibility. It carries no projection. A first-time refusal for an ineligible destination is the HTTP 409 `not_eligible` error envelope with no sequence.

Terminal codes are closed: `invalid_operation` 404 (unknown, malformed or unverifiable handle, or a handle that is not yet valid), `operation_expired` 409 (past the owner-issued hard expiry, or from a retired/non-accepted epoch), `operation_conflict` 409 (same actor and handle, different destination/origin/proof payload), `unauthorized` 403 (a different actor presents the handle), `not_eligible` 409 (first use of a handle while the source is no longer readable, the destination is not ready, provenance-invalid, or no longer readable/writable), `exhausted` 409 (sequence space exhausted), `transient` 503 (provider or storage failure, including an unprovable server `ReadTime`, database identity or durable cutoff). `restart_required` is **not** a record-opened outcome; an unavailable clock/cutoff/identity is `transient` and allocates nothing. A current source-read failure for the bound actor is part of eligibility, not a foreign-actor `unauthorized`.

Verification order is fixed, and a later step is never evaluated after an earlier refusal:

1. authenticated request context — 401 `unauthorized`;
2. strict decode and bounds — 400 `invalid`;
3. hash the handle and read the open record — 404 `invalid_operation`;
4. actor match — a different actor receives 403 `unauthorized`, with no payload, epoch or existence detail;
5. host-bound database identity, strong server admission `ReadTime`, durable cutoff, epoch and 24-hour expiry — 409 `operation_expired`, or 503 `transient` when server time, identity or monotonic evidence cannot be proven; any denial that advances cutoff/failclosed history is committed before the error is returned;
6. payload digest comparison — 409 `operation_conflict`;
7. current source readability (the declaring repository/folder under the actor);
8. current destination `ResolveGitHubProject` read, `AuthorizeGitHubProjectWrite` write, `merged_ready` readiness and sealed provenance;
9. replay/eligibility branch (table below);
10. sequence transaction — 409 `exhausted` or 503 `transient`.

Steps 7–8 are rechecked on **every** attempt, including a retry of an already-opened handle, and they run before the replay/eligibility branch so that a later generic write-authority return cannot bypass the owner's revoked-replay behaviour. A first-use failure at steps 7–8 is 409 `not_eligible` with no sequence; a stored same-payload replay that fails them is 200 `not_eligible` with the original sequence.

Closed outcome matrix:

| Condition after steps 1–6 | Outcome | HTTP | Sequence | Projection |
|---|---|---|---|---|
| Handle is issued, no receipt exists, copy currently eligible | `opened` | 200 | new, next actor sequence | current projection |
| Handle is issued, no receipt exists, copy currently ineligible | `not_eligible` | 409 error | none | none |
| Receipt exists, same payload, copy currently eligible | `opened` replay | 200 | original | current projection |
| Receipt exists, same payload, source unreadable or destination read/write/readiness/provenance lost | `not_eligible` | 200 | original | none |
| Receipt exists, different payload | `operation_conflict` | 409 error | none | none |
| Handle past expiry or retired epoch | `operation_expired` | 409 error | none | none |
| Handle unknown, malformed or unverifiable | `invalid_operation` | 404 error | none | none |
| Different actor presents the handle | `unauthorized` | 403 error | none | none |
| Server `ReadTime`, database identity or monotonic evidence unavailable | `transient` | 503 error | none | none |
| Sequence space exhausted | `exhausted` | 409 error | none | none |

Semantics:

- Same handle and same payload, first successful call: reauthorize, allocate the next actor sequence in one transaction, write the opened receipt, and return it.
- Same handle and same payload, later call: return the original sequence. The projection is recomputed under current authority; if eligibility is gone, return `not_eligible` with the original sequence and no projection. A revoked retry never discloses the old projection as current eligibility.
- Same handle, different payload: `operation_conflict`, no sequence, no projection.
- Different handle, genuine later entry: a new sequence. Reopening advances order; earlier receipts are unchanged.
- Foreign actor: `unauthorized` with no disclosure of existence, epoch or payload.

**Rationale and reuse evidence.** The environment-operation code in this repository already models a receipt with `PayloadDigest`, `AcceptedAt`, `ReplayUntil` and a status (`datatug-core@30d63d2` `pkg/dto/environment_state.go:66`), and treats a changed payload as a conflict. This contract reuses that shape of reasoning without reusing that store. `sequence` is a decimal string because JSON numbers cannot represent the full `1..9007199254740991` range without client-side precision assumptions.

**Failure behaviour.** `transient` leaves the handle issued and unopened; the client may retry the same handle. A domain refusal that advances cutoff or failclosed history is committed before the error is returned, so a later backward clock cannot revive it; a failed fence commit returns `transient` and asserts no expiry. A crash after the receipt transaction commits is invisible to the client: the retry reads the receipt and returns the original sequence. A crash before commit leaves the handle issued and allocates no sequence. A request admitted before expiry may commit and respond after expiry; that boundary is explicit and does not extend the handle. An expired, retired or reclaimed handle can never be accepted as fresh issuance; unknown is `invalid_operation`.

#### REQ: wire-decoding

**Decision.** Decoding is strict and shared by all three routes plus the additive create field:

- Reject unknown fields at every depth (`DisallowUnknownFields` alone is insufficient for nested raw objects; the existing create decoder at `api4datatug/http_github_project_create.go:173` is the model).
- Reject an explicit JSON `null` for every field, including optional ones. Absence is expressed by omission, never by `null`. This is what makes "absent" and `"cloud"` distinguishable claims.
- Reject duplicate decoded names case-insensitively, including alias pairs such as `cursor`/`Cursor` and `operationId`/`operationID`. At most one spelling of `operationID` remains accepted for the existing create route, preserving current behaviour.
- Reject non-UTF-8 input and any control character in a string field other than the fields whose existing validators already permit them.
- Reject oversized bodies before decoding (7 KiB), oversized cursors (1024 bytes), oversized `openOperationId` (exactly 43 base64url characters), oversized `expectedProofRef` (256 bytes), an invalid `sourceRevision` shape and oversized identifiers.
- Require the full `TrainingCopyOrigin` shape wherever an origin is supplied: `declaringProject` plus `sourceRevision` plus `sourceReceiptRef`. A bare project ref where an origin is required is `invalid`, never silently widened.

**Rationale and reuse evidence.** The current create route is already stricter than default JSON: it scans raw members for the `operationId` alias and then applies `DisallowUnknownFields` (`api4datatug/http_github_project_create.go:173`, `:189`). Extending that pattern keeps one decoding discipline. Without an explicit null rejection, `{"projectApi":null}` would decode to the same Go value as omission and silently forge the "absent transport" claim on which the version-3 digest depends.

**Failure behaviour.** Any decoding failure is HTTP 400 `invalid` with no side effect. The create route keeps its existing error taxonomy (`invalid`, `source_too_large`, `unauthorized`, `conflict`, `outcome_uncertain`, `service_evidence_unavailable`).

### Identity and Creation

#### REQ: create-expectation

**Decision.** Keep `POST /v0/datatug/projects/create_project?store=github.com` and every existing request field and alias. Add one optional top-level field, `trainingCopySourceExpectation`:

```json
{"schemaVersion":1,"declaringProject":{"storeId":"github.com","projectId":"backend@datatug@training-source","branch":"main"}}
```

The existing create request already carries two independent roles: `source` is the original pinned project to read, and `github` is the destination repository binding/head to create. At `api4datatug/http_github_project_create.go:272–287` the native handler assigns `command.Source.Project` from `request.source` and the destination `Binding`/`ExpectedHead` from `request.github` independently. They are **not** required to name the same repository, folder, branch or head. A copy from `datatug/backend/training-source@main` into `acme/training-copy/imported@copy-main` is a valid training-copy creation, as is a copy into an initially empty destination repository or a different folder. No source-equals-destination cross-check is added, and the earlier r1 "pre-existing missing cross-check" diagnosis is withdrawn.

Closed rules:

- Available only when the pinned `source` object is present. With a template-only/demo request it is `invalid`.
- `schemaVersion` is the integer `1`; any other value is `invalid`.
- `declaringProject` is a `TrainingCopyProjectRef` with `storeId` exactly `github.com`, `spaceID` absent and `projectApi` absent or `cloud`; a `spaceID` on a GitHub declaring ref or an arbitrary `projectApi` value is `invalid`, and a valid shared Firestore ref or local ref used as the declaring project is `unsupported_source` (a valid ref, but not a GitHub source).
- `branch` is present, is a nonempty exact branch string and equals the admitted **`source.branch`**, never the destination `github.branch`. Because the expectation declares the original source, a destination on another branch is valid; an expectation on another branch than the source pin is `conflict`.
- `projectId` is the canonical GitHub form minted by the native address owner (see `REQ: canonical-identity`). The server parses it as `repo@org@folder`, resolves the repository under the actor, requires the resolved immutable `repositoryID` to equal `source.repositoryID`, requires the resolved owner/name to match `source.owner`/`source.name` case-insensitively and the folder to equal `source.folder` exactly, then normalizes to the canonical address stored for that `(repositoryID, folder)`. An owner-published old alias resolves through its stored current names and must yield the same immutable repositoryID/folder before normalization. A request string that neither equals the stored canonical address nor normalizes to it is `conflict`; a repository/folder/owner mismatch is `conflict`; a malformed form is `invalid`.
- The expectation never becomes origin authority. It is compared input: the server independently resolves and pins the source repository and commit/tree, and only verified evidence is sealed.
- Source pin completeness is required for an expectation-bearing request: `source.kind == "github-project"`, `source.repositoryID >= 1`, nonempty owner/name, valid folder, nonempty branch, a 40-lowercase-hex `source.commit` and a 40-or-64-lowercase-hex `source.tree`. The native `OpenProjectSnapshotAtHead`/`PrivateCloneFiles` path (`api4datatug/http_github_project_clone.go:16`, `githubstore4datatug/project_snapshot.go:64`) must verify the commit and that the admitted tree agrees; an unverifiable or incomplete pin is `invalid`/`source_too_large`, not a guessed revision.
- Destination admission is independent: the existing `AuthorizeRepositoryWithScopes` call authorizes `github.repositoryID/owner/name`; `CreateGitHubProject` validates destination quota/billing, `reserveGitHubCreate` writes the destination binding, and `finishGitHubCreate` performs setup readiness. The expectation does not authorize, fund or validate the destination.
- The expectation never changes version-2 semantics. A request without it remains exactly today's request, digest, replay and receipt. A request with it still uses the same create operation and operation ID.

Version-3 digest: when the expectation is present, the request digest is

```text
v3 = hex(SHA256(json(["github-shared-project-create/3", v2Hex, expectationCanonical])))
v2Hex = GitHubSharedProjectCreateDigest(...)   // unchanged function, unchanged bytes
expectationCanonical = ["training-copy-source-expectation/1", storeId, projectId, presenceMask, spaceIDOrNull, projectApiOrNull, branchOrNull]
presenceMask = 1*spaceIDPresent + 2*projectApiPresent + 4*branchPresent
```

`expectationCanonical` is embedded in the version-3 material as a JSON array value, not as a string. Times in any digest material are Unix seconds. Using the unchanged `v2Hex` as a component guarantees by construction that no existing version-2 byte string, alias, replay or receipt changes. The `projectId` in `expectationCanonical` is the **stored canonical** address for the verified `(repositoryID, folder)`, so a rename that normalizes through the owner mapping cannot change the digest.

Receipt adjunct: one immutable record is written in the same reservation transaction as the receipt, under the existing Space extension:

```json
{"schemaVersion":1,"receiptRef":"<64 hex>","originKey":"<64 hex>","bucketKey":"<64 hex>",
 "declaringProject":{"storeId":"github.com","projectId":"backend@datatug@training-source","branch":"main"},
 "repositoryID":424242,"folder":"training-source","sourceRevision":{"kind":"git-commit","value":"<40 hex>"},
 "verifiedTree":"<40 or 64 hex>","expectationDigest":"<64 hex>","verifiedAtUnix":1700000000}
```

The adjunct is stored at `spaces/{spaceID}/ext/datatug/trainingCopyProvenance/{hex(SHA256(commandID))}` and is not a mutation of the version-2 receipt. `receiptRef` is `hex(SHA256(json(["training-copy-receipt/1", spaceID, commandID])))`, at most 256 opaque bytes, not a storage path and not a capability. `declaringProject` records the complete normalized ref **including presence**, so absent and `cloud` transport are distinguishable; `originKey` is the full five-field key defined below. There is no `canonicalTransport` field that would collapse absence into one value.

Replay and conflict rules: same `operationID`, same authenticated actor, same destination binding/head/template and same expectation replays; adding the expectation, removing it, or changing any presence bit or value under an existing `operationID` is `conflict`. A destination-only change (new repository/folder/branch/head with the same operation ID) is also `conflict`, because the whole create command is request-bound. A version-2 receipt is never upgraded; it remains immutable and replayable, and it does not by itself become training-copy eligible. Missing evidence is never guessed.

**Rationale and reuse evidence.** `GitHubProjectCloneSource` (`models4datatug/shared_project.go:98`) has no `projectApi` and no presence evidence, so the server cannot reconstruct a transport selection from old bytes. `ProjectBrief` already carries `projectApi` and `branch` (`models4datatug/project.go:113`), and `EnvironmentScope` already uses pointer fields to preserve presence and digests them as a canonical array (`datatug-core@30d63d2` `pkg/dto/environment_state.go:6`, `facade4datatug/environment_state.go:44`). The version-3 scheme reuses both precedents instead of inventing a repository-ID string encoding. A separate immutable adjunct (rather than mutating `GitHubCreateSource`) keeps every existing version-2 field and digest byte-identical and keeps Space-owned provenance under existing Space extension ownership.

**Failure behaviour.** A forged repository, folder, branch, transport or Space claim is `unsupported_source` or `conflict` and writes no receipt, no adjunct, no locator, no admission and no quota. A destination admission failure writes no source provenance and returns the existing create taxonomy; a successful destination is never inferred from a failed source. A version-2 caller continues to create and replay exactly as before, but obtains no training-copy provenance. The existing create operation remains actor-, operation- and request-bound and idempotent; this feature reuses its replay semantics and does not add a second creation operation.

#### REQ: canonical-identity

**Decision.** `TrainingCopyProjectRef` is the owner's five-field object:

```json
{"storeId":"github.com","projectId":"backend@datatug@training-source","branch":"main"}
{"storeId":"github.com","projectId":"backend@datatug@training-source","projectApi":"cloud","branch":"main"}
{"storeId":"firestore","projectId":"project-1","spaceID":"space-1"}
{"storeId":"local-agent","projectId":"device-project-1","projectApi":"local","branch":"main"}
```

The first two are GitHub declaring refs (absent and explicit-cloud transport). The third is a valid shared Firestore ref. The fourth is a valid local ref. The type is owner-wide; P1 accepts only GitHub refs and refuses the other stores explicitly.

Fields:

- `storeId` — 1..64 characters. P1 accepts exactly `github.com`.
- `projectId` — 1..512 UTF-8 bytes; nonempty owner-minted canonical identity, never a display name, title or URL.
- `spaceID` — optional, present **only** under the native `isSharedProjectRef` predicate: `storeId` is `firestore`, and both `spaceID` and `projectId` match `^[A-Za-z0-9_-]{1,128}$`. It is never present on a GitHub or local ref, never inferred from ambient state, and presence-versus-absence is part of identity. `projectApi` MUST be absent whenever `spaceID` is present. (The shared predicate and these exact rules are pinned from `datatug/datatug-apps` `2cbfe30` `libs/datatug/main/src/lib/core/project-context.ts`.)
- `projectApi` — optional closed enum `"cloud"` or `"local"`. When present, `spaceID` MUST be absent and `branch` MUST be nonempty. `cloud` requires `github.com`/`github`; `local` requires a store that is neither GitHub nor Firestore.
- `branch` — exact branch string, at most 255 bytes with no CR/LF/NUL; nonempty when `projectApi` is present, otherwise optional. Never defaulted to HEAD or another branch.

Exactly `storeId` and `projectId` are always required. Absent optional fields are omitted; `null` is rejected. `equalProjectRef` semantics are the native five-field exact comparison, including presence versus absence. `projectRefToString` is only a stable persistence/scope encoding and never an authorization input. No folder, owner, name, title, commit, receipt reference, credential, email or display URL is a separate comparison field.

Normalization happens exactly once on trusted owner admission. The `github` store alias normalizes to `github.com` only through the existing native verified store mapping; canonicalization is reserved for a true verified alias and never repairs conflicting input. An embedded reference and an explicit branch that disagree are rejected. No ID is lowercased, no branch is defaulted, and no Space or transport is guessed.

**Canonical GitHub `projectId`.** The native address owner mints `projectId` as `NewGithubProjectID(providerOwner, providerName, normalizedFolder) = providerName + "@" + providerOwner + "@" + normalizedFolder` (`models4datatug/project.go:137`), parsed as three nonempty `@`-separated segments (`api4datatug/http_github_project_branches.go:105`), each validated by the existing GitHub owner/repository patterns and `template4datatug.ValidateFolder` (`models4datatug/github_project.go:21`). `providerOwner`/`providerName` are the **provider-returned canonical names** from `ResolveRepositoryByName` (`githubauth4datatug/provider.go:522`), not the caller's spelling; no arbitrary lowercasing is applied. The parsed `folder` is the normalized project folder; it is never dropped, so two project roots in one repository never compare equal.

The canonical address is stored once per immutable `(repositoryID, folder)` at `ext/datatug/trainingCopies/github-v1/repositoryAddresses/{addressKey}`, where `addressKey = hex(SHA256(json(["training-copy-repository-address/1", repositoryID, folder])))`. The record binds the immutable repository ID and folder to the native address string; two repositories cannot share an address record even if display names collide. The first verified admission mints and stores it; later verified admissions **normalize** to the stored `canonicalProjectId`. An owner-published `ext/datatug/trainingCopies/github-v1/repositoryAliases/{aliasKey}` maps an old address to `{currentOwner, currentName, repositoryID, folder, canonicalProjectId}`; it is written only by an owner-run verified rename operation and is honored only when live provider verification of the stored **current** owner/name resolves to that same immutable repository ID and folder. It is never accepted from a caller or written by a create/list request. A repository rename therefore does not change origin equality for a name the owner has verified: the **new** provider name resolves live to the same immutable `repositoryID`, and the mapping normalizes it to the stored canonical address. An **old** name is accepted only when the owner-published alias mapping records it and its stored current names still verify; otherwise the provider's rename refusal stands. A request whose declared owner/name resolves to a different `repositoryID` or folder, or whose string equals neither the stored canonical address nor the freshly minted current-address form, is a conflicting reference and is rejected; canonicalization never repairs conflicting input. A provider response that no longer matches the requested names is a refusal (`unauthorized`/`repository_denied`), never an empty origin and never another origin's copies. A `SharedProjectRef` recorded in discovery lacks `branch` and `projectApi`; it MUST NOT be presented as already satisfying this projection.

**Destination ref.** For the P1 GitHub row the client-addressable destination is its native GitHub address: `{storeId: "github.com", projectId: <minted destination>, projectApi: "cloud", branch: <destination branch>}`. The destination `projectId` is minted and normalized through the same `(repositoryID, folder)` canonical-address mapping as a declaring project, so a later rename cannot silently change the destination identity. The owning Space and shared-project ID are internal storage identity; they are **not** added to this ref. A combined `github.com` + `spaceID` + `projectApi` object is not a valid `TrainingCopyProjectRef` and is rejected by the shared predicate.

**`TrainingCopyOrigin`.** The full owner object has exactly:

| Field | Type | Invariant |
|---|---|---|
| `declaringProject` | `TrainingCopyProjectRef` | Complete normalized declaring identity, all five fields including presence. |
| `sourceRevision` | `{kind,value}` | For GitHub, `{"kind":"git-commit","value":"<40 lowercase hex>"}`. The exact source snapshot the owner read at creation, minted by the source owner. Never the walkthrough declaration digest and never a target asset revision. |
| `sourceReceiptRef` | opaque string ≤ 256 | Owner-minted reference to immutable creation evidence (the receipt plus its adjunct). Not a storage path, credential, email or transferable capability; resolves only through the owning store's authorization. |

A projection's `origin` is this complete object. `sourceRevision` and `sourceReceiptRef` are provenance, not selection equality: a copy of yesterday's revision is still a copy of the same declaring project and branch, but it MUST NOT be presented as containing current source assets.

**Equality and keys.**

```text
originKey = hex(SHA256(json(["training-copy-origin/2", storeId, projectId, presenceMask, spaceIDOrNull, projectApiOrNull, branchOrNull])))
presenceMask = 1*spaceIDPresent + 2*projectApiPresent + 4*branchPresent
bucketKey = hex(SHA256(json(["training-copy-origin-bucket/1", storeId, projectId])))
```

`originKey` preserves all five normalized fields and every presence bit; absent transport and `cloud` transport produce different keys. `bucketKey` is deliberately coarser (repository/folder address only) and is used only to find candidate origins; eligibility MUST then filter on the exact full `originKey`/full ref. A bucket is never conflated with an origin, and two branch or transport variants that share a bucket remain distinct origins. `sourceRevision` and `sourceReceiptRef` are not part of `originKey` and are not compared for eligibility.

**Rationale and reuse evidence.** Core's `ProjectRef` is `{storage, project}` only (`datatug-core@7dc8202` `pkg/dto/project_ref.go:6`) and cannot carry the transport presence or Space qualifier. The existing backend `SharedProjectRef` is `{storeId, spaceID, projectId}` (`models4datatug/shared_project.go:20`) and cannot carry `projectApi`/`branch` presence or a valid GitHub+Space combination. The five-field shape matches what the client actually addresses today: the project brief key is `repo@org@folder`, and the brief carries `projectApi` and `branch` (`models4datatug/project.go:113`), written by `writeProjectBrief` from `facade4datatug/github_project_create.go:547`. The immutable repository locator already keys by `(repositoryID, folder)` (`models4datatug/github_project.go:77`), which is the precedent for the canonical-address mapping.

**Failure behaviour.** Conflicting embedded/explicit refs, a `spaceID` outside the Firestore shared predicate, a `projectApi` together with `spaceID`, a `projectId` whose parsed owner/name do not resolve to the pinned `repositoryID`, or a Space/local selection all refuse without writing provenance. A repository rename produces a refusal for an old name unless the owner mapping resolves that requested name to the stored canonical address; it never produces a silent empty listing or a second origin.

### Authority

#### REQ: authority-seams

**Decision.** The contract names the existing seams it reuses and adds only the seams that genuinely do not exist. Source read authority and destination paid write authority are independent; neither substitutes for the other.

- **Source identity** — `githubauth4datatug.Provider.ResolveRepositoryByName` `provider.go:522`; signature `(ctx, firebaseUID, owner, name) (GitHubRepository, error)`; requires the returned owner/name to equal the request case-insensitively and exposes the immutable repository ID. Use: resolve the declaring repository under the actor.
- **Source credential** — `ProviderSet.ForUser` `provider.go:206`, `Provider.AuthorizeRepository` `:610`, `AuthorizeRepositoryWithScopes` `:617`; actor-bound per-request client, `RepositoryRead`/`RepositoryWrite`, installation and OAuth scopes checked. Use: prove current source read and current destination write.
- **Source pin** — `githubstore4datatug.OpenProjectSnapshotAtHead` `project_snapshot.go:64`; signature `(ctx, client, folder, branch, head) (*ProjectSnapshot, error)`; one immutable commit, one tree, at most 4096 entries. Use: verify the pinned commit/tree and the manifest at creation; a copy's recorded source revision is provenance, not a listing/open current-assets claim.
- **Source readability** — one new narrow read-only seam that composes the same source-membership (`ResolveGitHubProject`) and provider read authorization, confirming the actor can currently read the declaring repository/folder; it does not materialise files and does not require the historical commit to be the current branch head. Use: per-item list/open source revalidation. The creation path separately verifies the pinned commit/tree through `OpenProjectSnapshotAtHead`/`PrivateCloneFiles`; `readCloneSource` remains the create-time byte reader.
- **Source bytes** — `api4datatug.readCloneSource` `http_github_project_clone.go:16`; private path reauthorizes source membership, provider read scope and snapshot; public-demo path only for the exact demo repository. Use: existing copy read, not a new transport.
- **Destination read/membership** — `SharedProjectService.ResolveGitHubProject` `github_project_access.go:66`; checks ready locator/project, current linked contact and admission provenance; reads survive an ended Pro term. Use: destination readability and membership.
- **Destination write/billing** — `SharedProjectService.AuthorizeGitHubProjectWrite` `github_project_access.go:34`; additionally requires a current configured paid service. Use: list eligibility, admission and record-opened eligibility.
- **Destination membership detail** — `readCurrentGitHubProjectMember` `shared_project_ai_eligibility.go:150`; contact-linkage based, not creator-only, requires `AccessProtected` and empty `UserIDs`. Use: per-candidate reauthorization.
- **Destination provenance** — `verifyGitHubAdmissionSource` `shared_project_ai_eligibility.go:190`; compares receipt binding with the project binding and does not know the full training-copy origin. Use: extend with the version-3 adjunct; do not replace the existing check.
- **Setup readiness** — `GetGitHubProjectCreateStatus` `github_project_status.go:128`; `pending_merge` is never ready, and readiness requires exact setup bytes in the merged PR or a verified repair. Use: readiness derivation. Readiness does not wait for unrelated deployment CI unless native creation readiness already requires it.
- **Setup capabilities** — `GitHubSetupPullRequestRepository` `github_project_create.go:44`, `GitHubSetupRepairRepository` `:51`; create/read/verify/repair, optional interfaces. Use: preserve exactly.
- **Identifiers** — `IDGenerator` `ports.go:16`; `NewID(ctx) (string, error)`, host supplied. Use: destination project ID only, never an open handle.

Seams that are new and must be added, not inferred:

1. **Verified expectation comparison** — a facade function that, given the authenticated actor, the pinned `source`, the explicit `github` destination binding and the expectation, resolves the repository, requires the immutable `repositoryID` and normalized folder, authorizes a read at the pinned commit, verifies the tree, computes/normalizes the canonical `projectId`, compares the complete expected ref and returns sealed origin evidence or a typed refusal. It performs no destination billing check and no write.
2. **Training-copy provenance read** — a facade function that, given a destination Space/project, returns the sealed version-3 adjunct plus the immutable receipt identity, or `unsupported_provenance`. It never defaults a missing adjunct.
3. **Legacy discovery/backfill** — a bounded, server-only scanner over the existing `projectCreates` collection group that proves or excludes legacy candidates and records `legacyScan` state. It reads existing records; it does not create a second receipt or mutate a legacy receipt.
4. **Authoritative destination retirement** — a server-only `RetireTrainingCopyDestination` owner lifecycle seam accepting one `TrainingCopyTerminalDestinationEvidence` value (exact internal destination/provenance revision plus authoritative terminal lifecycle revision), plus a paged sweeper. Listing/open refusal never calls it; it is not a ready-project/Space deletion API and does not call `markGitHubCreateClosed`.
5. **Server-time transaction adapter** — one narrowly owned storage adapter over the actual native Firestore transaction that exposes the strong-read `DocumentSnapshot.ReadTime` and executes all partition/operation/actor/cutoff reads and writes in that **same** underlying transaction. The host composes the real client; the domain algorithm and outcomes stay backend-owned. It does not open a second SDK transaction beside a DAL transaction, accept a pre-request cached sample, use a PITR/ReadTime override/historical/read-only snapshot, or fabricate a zero timestamp for a missing sample.
6. **Host-bound database identity** — a composition/startup port that acquires the Firestore Admin Database resource for the configured `projects/{project}/databases/{database}`, verifies its resource name and system-generated uid against the immutable expected deployment identity/recovery floor, and binds that exact client/database configuration for the process lifetime. Admin metadata absence or mismatch fails closed; it never silently rebinds. Neither `Transaction.Get` nor `DocumentSnapshot` supplies this uid.
7. **Controlled time recovery and reclamation floor** — an owner-run `RecoverTrainingCopyTime(epoch, cutoff)` seam using the same verified host-bound identity/floor and a fresh server `ReadTime`; it advances durable recovery/epoch/cutoff, is not a browser route, never lowers a value, and is only callable after all old issuer/validator instances are drained.
8. **Verified repository alias publication** — an owner-run `PublishTrainingCopyRepositoryAlias` seam that writes a `repositoryAliases` record only after provider verification of the immutable repository ID, current owner/name and folder. It is not a browser route, is never caller-provided and cannot change the canonical address of an existing repository.

**Rationale and reuse evidence.** `ResolveGitHubProject` deliberately outlives a Pro term while `AuthorizeGitHubProjectWrite` requires a current paid service; conflating them would either hide a copy from a legitimate reader or list a lapsed payer. The pending-setups and capabilities routes are explicitly not admission or issuance: the former is actor-filtered recovery metadata (`github_project_status.go:59`), the latter a per-project probe that sets `QuerySave` by probing authority (`http_github_project_capabilities.go:57`). `markGitHubCreateClosed` (`github_project_status.go:264`) refuses unless the operation/project/locator are `pending_merge`/`needs_review`; it is pending-setup cancellation, not ready-project deletion, and is never described as the latter. At this exact revision `cloud.google.com/go/firestore@v1.26.0` exposes `DocumentSnapshot.ReadTime` and native `Transaction.Get`/`GetAll`, but `dalgo2firestore@v0.10.40` copies only record data and drops all snapshot time metadata, so the existing backend `dal.DB` has **no** ReadTime port. The adapter in seam 5 and the Admin identity in seam 6 are therefore new proposed implementation dependencies, not existing Main behavior.

**Failure behaviour.** Every seam fails closed with the existing taxonomy (`ErrSharedProjectUnauthorized`, `ErrGitHubProjectNotRegistered`, `ErrGitHubRepositoryDenied`, `ErrCredentialMissing`, `ErrReauthorizationRequired`, `ErrGitHubOutcomeUncertain`). A missing provider or service port is 503, exactly as the existing handlers do at `api4datatug/http_github_project_create.go:207`. Missing or zero server `ReadTime`, an absent/mismatched Admin database resource or uid, an unproven recovery floor, or an uncommitted denial fence is 503 `transient` with no sequence and no capability.

### Storage and Discovery

#### REQ: storage-placement

**Decision.** All new index, ordering and snapshot state is server-only under the approved `ext` root; Space-owned provenance stays under the existing Space extension. There is no new root and no browser read or write. The shared origin-destination pointer is the authoritative candidate identity, independent of any actor's current eligibility or order; actor eligibility is recomputed on every read and never encoded by deleting that pointer.

Exact paths. Every record below is a Firestore **document** under the existing `ext/datatug` document. The global partition document is the four-segment `ext/datatug/trainingCopies/github-v1`; there is no `partitions` segment. Every document path has an even segment count and every collection parent has an odd count. A placeholder is never a root: all paths start at the single `TrainingCopyGlobalKey()` root and contain no arbitrary prefix.

| Record | Full document path | Segments | Immediate collection parent | Native document factory | Document fields and queries |
|---|---|---|---|---|---|
| Partition | `ext/datatug/trainingCopies/github-v1` | 4 | `ext/datatug/trainingCopies` | `NewTrainingCopyPartitionRecord` | `schemaVersion`, `formatGeneration`, `acceptanceCutoff`, `clockRecoveryRequired`, `recoveryEpoch`, `minimumAcceptedEpoch`, `issuerEpoch`, `cursorHmacKey`, `cursorKeyEpoch`, `liveSnapshotCount`, `chargedBytes`, `liveReceiptCount`; read and updated inside the trusted transaction described in `REQ: issuance-time`. |
| Actor counter | `ext/datatug/trainingCopies/github-v1/actors/{actorHash}` | 6 | `ext/datatug/trainingCopies/github-v1/actors` | `NewTrainingCopyActorRecord` | `actorID`, `sequence`, `issuedOrdinal`, `liveReceipts`, `liveSnapshots`, `chargedBytes`; document-ID lookup only; aggregate counters are never reset. |
| Actor destination edge | `ext/datatug/trainingCopies/github-v1/actors/{actorHash}/destinations/{destinationKey}` | 8 | `ext/datatug/trainingCopies/github-v1/actors/{actorHash}/destinations` | `NewTrainingCopyActorDestinationRecord` | `destinationKey`, sealed `destinationProject`, `latestSequence`, `orderRevision`; one latest edge per actor and destination. |
| Repository address | `ext/datatug/trainingCopies/github-v1/repositoryAddresses/{addressKey}` | 6 | `ext/datatug/trainingCopies/github-v1/repositoryAddresses` | `NewTrainingCopyRepositoryAddressRecord` | `repositoryID`, `folder`, `canonicalProjectId`, `mintedFrom`; document-ID lookup by `addressKey`. |
| Repository alias | `ext/datatug/trainingCopies/github-v1/repositoryAliases/{aliasKey}` | 6 | `ext/datatug/trainingCopies/github-v1/repositoryAliases` | `NewTrainingCopyRepositoryAliasRecord` | `currentOwner`, `currentName`, `repositoryID`, `folder`, `canonicalProjectId`, `publishedBy`; document-ID lookup by `aliasKey`. |
| Bucket | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}` | 6 | `ext/datatug/trainingCopies/github-v1/buckets` | `NewTrainingCopyBucketRecord` | `bucketKey`, `legacyRevision`, `legacyScanState`, `exclusionBranches`, `exclusionUnknownBranch`; document-ID lookup. |
| Legacy scan status | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/legacyScan/status` | 8 | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/legacyScan` | `NewTrainingCopyLegacyScanRecord` | `state`, `scannedRows`, `exclusionCount`, `legacyRevision`, `bounds`; `legacyScan` is a collection and `status` is its fixed document ID, never a bare collection treated as a record. |
| Origin | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}` | 8 | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins` | `NewTrainingCopyOriginRecord` | `originKey`, `bucketKey`, sealed `declaringProject`, `membershipRevision`, `pointerCount`; document-ID lookup by `originKey`. |
| Origin-destination pointer | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/destinations/{destinationKey}` | 10 | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/destinations` | `NewTrainingCopyOriginDestinationRecord` | `originKey`, `destinationKey`, sealed `destinationProject`, `state`, `readinessRevision`, `provenanceRevision`, `lifecycleRevision`, `actorEdgeCount`; ordered by document ID in bounded pages of 100 and read at most 1,001 pointers. |
| Destination-actor edge | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/destinations/{destinationKey}/actors/{actorHash}` | 12 | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/destinations/{destinationKey}/actors` | `NewTrainingCopyDestinationActorRecord` | `actorHash`, `latestSequence`, `orderRevision`; used by bounded per-destination retirement/deletion only after authoritative terminal evidence. |
| Order revision | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/orderRevisions/{actorHash}` | 10 | `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/orderRevisions` | `NewTrainingCopyOrderRevisionRecord` | `actorHash`, `orderRevision`; bumped in the same transaction as every sequence or receipt-reclamation change to that actor's order for this origin. |
| Open operation | `ext/datatug/trainingCopies/github-v1/openOperations/{tokenHash}` | 6 | `ext/datatug/trainingCopies/github-v1/openOperations` | `NewTrainingCopyOpenOperationRecord` | `actorID`, `actorHash`, `originKey`, `bucketKey`, `destinationKey`, sealed origin and destination refs, `payloadDigest`, `epoch`, `ordinal`, `issuedAt`, `expiresAt`, `state`, `sequence`; document-ID lookup by `tokenHash`. |
| Snapshot manifest | `ext/datatug/trainingCopies/github-v1/snapshots/{snapshotID}` | 6 | `ext/datatug/trainingCopies/github-v1/snapshots` | `NewTrainingCopySnapshotRecord` | `snapshotID`, `generation`, `actorHash`, `originKey`, `state`, `candidateCount`, `chunkCount`, `bytes`, `expiresAt`, `nextIndex`, `emittedCount`, `released`; bounded actor-scoped equality query on `actorHash`, no composite index. |
| Snapshot chunk | `ext/datatug/trainingCopies/github-v1/snapshots/{snapshotID}/chunks/{index}` | 8 | `ext/datatug/trainingCopies/github-v1/snapshots/{snapshotID}/chunks` | `NewTrainingCopySnapshotChunkRecord` | `index`, `bytes`, `digest`, canonical row payload; document-ID ordered. |
| Space provenance adjunct | `spaces/{spaceID}/ext/datatug/trainingCopyProvenance/{hex(SHA256(commandID))}` | 6 | `spaces/{spaceID}/ext/datatug/trainingCopyProvenance` | `NewTrainingCopyProvenanceRecord` | Existing Space-owned provenance fields from `REQ: create-expectation`; document-ID lookup by the command digest. |

The version-3 provenance adjunct and the existing `projectCreates` receipt stay under `spaces/{spaceID}/ext/datatug/trainingCopyProvenance` and the existing `projectCreates` collection, which is existing Space extension ownership. The Space owner remains the authority for Space membership, archive and deletion; this feature adds no Space deletion operation.

The only listing queries are: the exact origin's `destinations` collection in document-ID order; the actor's `destinations` collection in document-ID order; `snapshots` filtered by `actorHash` in document-ID order; `snapshots/{snapshotID}/chunks` in document-ID order; and the existing collection-group `projectCreates` scan. No query uses `GetAll` as an enumeration, and no query spans an arbitrary root.

**Structural path acceptance.** A future structural test enumerates every factory and every literal path in this document and requires: even document/odd collection parity; the exact four-segment `ext/datatug/trainingCopies/github-v1` global document and no `partitions` segment; every collection parent immediately above its document; exactly one key segment per non-partition record, with the fixed `legacyScan/status` document as the only id-less special case; nonempty UTF-8 segments, with segments equal to `.` or `..`, any `/` inside a segment, or any control character refused; every hash key produced by its declared factory over UTF-8 bytes (non-ASCII actor, folder and receipt inputs included); and refusal of any path assembled from a caller-supplied prefix or a different root. No factory may accept an arbitrary prefix, and no ellipsis is a key-factory contract.

Key factories to add in `models4datatug`: `NewTrainingCopyPartitionRecord`, `NewTrainingCopyActorRecord`, `NewTrainingCopyActorDestinationRecord`, `NewTrainingCopyRepositoryAddressRecord`, `NewTrainingCopyRepositoryAliasRecord`, `NewTrainingCopyBucketRecord`, `NewTrainingCopyOriginRecord`, `NewTrainingCopyOriginDestinationRecord`, `NewTrainingCopyDestinationActorRecord`, `NewTrainingCopyLegacyScanRecord`, `NewTrainingCopyOrderRevisionRecord`, `NewTrainingCopyOpenOperationRecord`, `NewTrainingCopySnapshotRecord`, `NewTrainingCopySnapshotChunkRecord`, `NewTrainingCopyProvenanceRecord`, plus hashes `TrainingCopyActorHash`, `TrainingCopyOriginKey`, `TrainingCopyBucketKey`, `TrainingCopyDestinationKey`, `TrainingCopyTokenHash`, `TrainingCopyReceiptRef`, `TrainingCopyRepositoryAddressKey`, `TrainingCopyRepositoryAliasKey`.

`TrainingCopyGlobalKey()` is the **single** new global factory and returns `ext/datatug` through the approved root; the partition document is that key plus `trainingCopies/github-v1`. It MUST delegate to the accepted Main `GlobalExtensionKey()` and define no second key, and it is the only place this feature names the global parent. Before implementation, the exact accepted parent landing/API is revalidated. The unlanded WIP file is not imported or copied. The hierarchy is not digest material: no contract digest or example embeds a storage path, and `receiptRef` remains the existing opaque `(spaceID, commandID)` formula, not a path or capability.

Hashes:

```text
actorHash = hex(SHA256(json(["training-copy-actor/1", actorID])))
destinationKey = hex(SHA256(json(["training-copy-destination/1", internalSpaceID, internalSharedProjectID])))
tokenHash = hex(SHA256(json(["training-copy-open/1", openOperationId])))
receiptRef = hex(SHA256(json(["training-copy-receipt/1", spaceID, commandID])))
addressKey = hex(SHA256(json(["training-copy-repository-address/1", repositoryID, folder])))
aliasKey = hex(SHA256(json(["training-copy-repository-alias/1", storeId, projectId])))
```

`destinationKey` is an internal storage identity only; the client `destinationProject` ref never contains the internal Space or shared-project ID. Storage documents may hold the raw actor ID for audit, exactly as `SharedProjectCreateReceipt.ActorID` does today; keys remain hashed so the index cannot be enumerated by guessing a UID.

Writes are added only inside existing transactions that already own the relevant authority, and only for an **expectation-bearing** request: the canonical address, bucket/origin (if absent), origin-destination pointer, legacy-scan `pending` state and version-3 adjunct are written in `reserveGitHubCreate` (`facade4datatug/github_project_create.go:290`) together with the project, receipt, locator, operation, admission and contact writes. Repository alias records are never written by create/list; only the owner-run `PublishTrainingCopyRepositoryAlias` seam writes them after verification. For an expectation-bearing request the pointer becomes `listed` and bumps its origin `membershipRevision` in `finishGitHubCreate` (`:495`); a version-2 creation has no pointer and the finalizer makes no training-copy change. A version-2 request without the expectation writes none of this state and keeps its exact existing transaction, digest, replay and receipt behavior. `markGitHubCreateClosed` (`github_project_status.go:264`) is left to its native pending-setup cancellation and is not used as a ready-deletion hook.

Deletion and lifetime policy:

- **Actor refusal is not retirement.** Any listing/open revalidation that observes a missing, closed, revoked, non-ready, source-unreadable, membership-lost, provider-denied or paid-write-denied destination for the authenticated actor transactionally withholds **only that actor's** item, operation or projection. It MUST NOT mutate or delete the shared origin-destination pointer, another member's destination-actor edge, another member's `latestSequence`, the origin `membershipRevision`, or this actor's retained order. A transient provider error remains transient. Reversible readiness or billing state preserves discoverable candidate identity for later reauthorization. A denied actor sees withheld identity and no projection; every other eligible member still discovers the same candidate and its own order. Cleanup never runs from an actor refusal.
- **Authoritative global retirement.** Only the named `RetireTrainingCopyDestination` owner lifecycle seam may retire the shared candidate. It accepts one server-owned, non-browser `TrainingCopyTerminalDestinationEvidence` value that binds the exact internal destination identity, the sealed provenance revision and the authoritative terminal lifecycle revision. Permitted evidence is only: a native ready-project deletion/tombstone, a Space deletion fence, a permanently invalidated immutable provenance binding, or owner-verified final destination removal. An individual actor's 403, missing credential, lapsed payer, provider outage, pending readiness or generic "does not validate" result is **not** terminal evidence. The retirement transaction first fences the pointer `retiring` and bumps the pointer/origin lifecycle revision in the same transaction; a bounded sweeper then deletes related global actor edges and charged storage. `markGitHubCreateClosed` remains native pending-setup cancellation only and is never used as this terminal evidence.
- **Reversible withholding and recovery.** A destination-wide reversible state (not an actor-specific refusal) uses an explicit nonterminal `withheld-reversible` state/revision and performs no destructive global cleanup. On recovery, a fresh authoritative native destination readiness/provenance check makes the same candidate visible to each newly eligible actor, retaining pointer identity and that actor's order. If an authoritative terminal deletion is reversed by a genuinely new destination creation, a new native destination/provenance identity is required; the tombstoned old receipt is never silently resurrected.
- **Pending creation.** A pointer left `pending` by a failed or abandoned creation is fenced and reclaimed by the bounded sweeper after its create operation is terminal or its reservation lease expires; it was never listed.
- **Bounded retirement cleanup.** The paged `RetireTrainingCopyDestination` sweeper processes at most 50 per-destination actor edges per transaction, each deleting that actor's per-destination edge and matching actor-destination edge, and advancing a durable cursor. Per-open receipt records are never bulk-scanned or deleted by destination; they are reclaimed by their own hard-expiry reclaimer (bounded in time) and decrement `liveReceipts`, and a destination that is gone makes them ineligible immediately. After all actor edges are gone, one transaction deletes the pointer and, when it was the last pointer, the origin. There is no all-members/all-opens deletion transaction. A failed retirement transaction leaves the pointer fenced and the bytes charged; a retry continues from the durable cursor and never double-releases.
- **Actor.** The actor record is retained for the lifetime of the authenticated account, even when `liveReceipts`, `liveSnapshots` and copies are all zero. Sequence and issued ordinal are never reset on emptiness. On permanent account deletion, all handles must already be past hard expiry and all snapshots reclaimed; the actor record may then be deleted only if the auth provider's UID is never reassigned. If that cannot be proven, a single O(1) `retiredActors/{actorHash}` high-water record (`maxSequence`, `maxOrdinal`, `maxEpoch`) is retained forever instead; there is no per-ID tombstone ledger.
- **Space.** Space archival and deletion are owned by the native Space lifecycle. Archival is a reversible owner state: it only withholds the affected actor eligibility and does not retire the shared candidate. A verified Space deletion fence is authoritative terminal evidence and may invoke `RetireTrainingCopyDestination`. This feature does not claim that Space deletion traverses `markGitHubCreateClosed`, and it does not add a Space deletion route.
- **Snapshots.** Reclaimed at 15 minutes, or earlier on cancel/error, through the charged states in `REQ: snapshot-budgets`.
- **Issued opens.** Issued-unopened handles are reclaimed after their hard expiry plus one hour of grace. Opened receipts are reclaimed after their hard expiry plus grace; only the actor-destination latest-sequence edge is retained, one per destination.
- **Origin evidence.** The immutable receipt and provenance adjunct are native retained evidence and are never rewritten. The origin index document is retained while any pointer exists.

Firestore policy and indexes: every path above is server-only; rules deny client read and write on `ext/datatug/trainingCopies/{document=**}` and on `spaces/{space}/ext/datatug/trainingCopyProvenance/{document=**}` before activation, exactly as the existing server-only roots do (`models4datatug/shared_project_admission.go:11`). Listing uses single-collection document-ID ordering for the origin `destinations` and actor `destinations` collections, the actor-scoped `snapshots` equality query, and `snapshots/{snapshotID}/chunks`; no composite index is introduced. The legacy scan uses the existing collection-group `projectCreates` query (the same DAL collection-group pattern as `facade4datatug/protected_project_inventory.go:160`), so collection-group indexing for `projectCreates` must be enabled; no new composite index is introduced.

**Rationale and reuse evidence.** `spaces/{space}/ext/datatug` is the existing Space extension key (`models4datatug/shared_project.go:52`); receipts already live at `projectCreates/{sha256(commandID)}` (`:174`) and admissions at `projectAdmissions/{projectID}` (`models4datatug/shared_project_admission.go:113`). The global extension is required because a per-Space counter cannot order one actor's opens across Spaces. The alternative — keeping the counter in the actor's user record — was rejected because `users/{uid}/ext/datatug` is a user-owned index that clients already read and rewrite (`models4datatug/project.go:122`), and the contract forbids browser-visible ordering state. The alternative of a new root collection was rejected because the root policy explicitly lists `ext` as approved and the two DataTug GitHub roots as legacy; `ext/datatug` is already an accepted Main server-only key (`infrastructureroots/monitor.go:146`, `facade4datatug/watch_events.go:471`).

**Failure behaviour.** A missing partition document is initialized once inside the trusted transaction only after the host-bound Admin database resource/uid and the deployment recovery floor are verified; it records those verified values plus a fresh server `ReadTime` as the initial cutoff. A missing or zero server sample, an absent partition without proven identity, or a mismatched recovery attestation fails closed (`transient`) for both validation and issuance until controlled `RecoverTrainingCopyTime` runs. A missing canonical address mapping is created only from a provider-verified source; a conflicting mapping refuses. No browser write path exists.

#### REQ: candidate-discovery

**Decision.** Candidate discovery is an index query plus a bounded legacy scan, never a `GetAll` and never a creator-only substitute.

- **New copies.** At creation, one origin-destination pointer is written for the verified origin and destination, regardless of who created it. Any current member's new copy is therefore indexed.
- **Listing one declaring project.** Before any index read, the requested ref is normalized exactly once: the owner parses `projectId` to `(repo, owner, folder)`, resolves the repository under the actor, uses the immutable `repositoryID` and the `ext/datatug/trainingCopies/github-v1/repositoryAddresses/{addressKey}` mapping (when present) to obtain the stored canonical `projectId`, and computes `bucketKey`/`originKey` from that canonical value. If the requested name is an owner-published old alias, the owner instead resolves the alias record's stored current owner/name, requires the same immutable `repositoryID` and folder, and then uses the stored canonical address. Listing never creates a mapping or alias. The owner then resolves the exact `originKey` under the coarser `bucketKey`, reads that origin's `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/destinations` collection ordered by document ID in bounded pages of 100, and reads at most 1,001 pointers. It then applies the exact full-ref filter (full `originKey`/five-field comparison) so two origins sharing a bucket never mix.
- **Eligibility is never inferred from the index.** Each candidate is reauthorized with the source-read and destination read/write/readiness/provenance seams before emission; the index supplies candidate references only. A reauthorization denial withholds that candidate for the requesting actor only and never mutates the shared pointer or another member's view.
- **Legacy and unverifiable candidates.** A pre-contract copy has no pointer and a version-2 receipt with no `projectApi`/`spaceID` evidence for the declaring source. It therefore cannot prove the complete five-field origin and is **not** offered. To avoid collapsing that population into `empty`, each bucket carries a durable `legacyScan` state: a bounded, server-only scan of the existing `projectCreates` collection group (same DAL collection-group pattern as `protected_project_inventory.go:160`) matches receipts whose normalized `GitHub.Project` source has the same `(repositoryID, folder)` bucket. A receipt with a valid version-3 adjunct but a missing pointer can be re-indexed; a version-2/ambiguous receipt is recorded as a bounded non-identifying exclusion for its known branch (or for every branch when the branch is absent), and is never guessed. The scan is at most 10,000 receipt rows and 1,000 exclusion entries (1 MiB canonical state) per bucket; exceeding either is `listing_limit`, never `empty`. A scan that has not completed also returns `listing_limit`. An exact origin with a completed bucket scan and no matching exclusion yields `empty`; an exact origin with a matching exclusion yields `ok` empty with `provenance-exclusions`. Legacy discovery/backfill and re-indexing distinguish an actor's refusal or exclusion from authoritative global terminal retirement; a scan may never use another actor's refusal to retire a shared candidate.
- **Non-identifying exclusion signal.** Exclusions are recorded as a bounded flag set keyed only by branch (plus a bucket-wide "unknown branch" flag) and emitted only through `completeness: "provenance-exclusions"`; no excluded ID, title, count or reason is exposed. A candidate pointer whose provenance later becomes unverifiable is withheld for that snapshot and sets the same boolean; it is not retired globally unless the authoritative terminal evidence says the immutable provenance binding is permanently invalid.
- **No hidden truncation.** There is no first-20/first-50 creator-only substitute and no `truncated` boolean that pretends to be complete.

**Rationale and reuse evidence.** The only exhaustive-looking existing query is the pending-setup query, which is capped and actor-filtered (`facade4datatug/github_project_status.go:27`, `:69`). The repository's query convention already uses document-ID ordering and an explicit `Limit` (`:69`), and the protected-project inventory proves a server-only collection-group scan with a hard local ceiling that fails closed rather than returning a truncated count (`facade4datatug/protected_project_inventory.go:24–31`, `:222`). A scan over all Space projects would be unbounded and would also read projects the actor cannot see; scanning the receipt collection group is the narrow existing evidence source that contains both the pinned source and the destination binding.

**Failure behaviour.** A read error during discovery is `transient` (503) and releases the reservation. A candidate that fails the requesting actor's reauthorization is withheld for that page only; the shared pointer and every other member's visibility/order are untouched, and a reversible readiness or billing loss leaves the candidate discoverable for a later eligible request. Only authoritative terminal evidence passed to `RetireTrainingCopyDestination` may fence the shared pointer globally. An origin with a completed scan and no eligible pointer yields `empty` only when `completeness` is `complete`; an origin with ambiguous legacy candidates yields `ok` empty with `provenance-exclusions`. An incomplete scan is `listing_limit`.

#### REQ: snapshot-budgets

**Decision.** Listing pages are served from a durable, bounded snapshot so that a multi-page enumeration is coherent and cannot be turned into an unbounded materialisation.

Bounds (preserved owner values; tighten only by an equivalent reviewed owner bound):

| Parameter | Default | Behaviour on breach |
|---|---|---|
| Items per page | 50 | Caller cannot exceed; no smaller silent cap. |
| Snapshot identities | 1,000 | `listing_limit`; never silent truncation. |
| Snapshot lifetime | 15 minutes | `restart_required`; partial pages are never complete. |
| Cursor encoding | ≤ 1 KiB, opaque | Invalid/tampered/foreign/expired cursor rejected without disclosure. |
| Logical canonical snapshot state | ≤ 1 MiB UTF-8 | `listing_limit`; refuse before publishing any partial snapshot; distinct from aggregate charged bytes. |
| Build reservation per BUILDING snapshot | 1 count and 4 MiB of the same actor/partition ledger | `listing_limit`; atomically reserved before any allocation. |
| Live snapshots per actor | 4 | `listing_limit`; a fifth concurrent first page is refused, not silently evicted. |
| Charged bytes per actor | 4 MiB | `listing_limit`; aggregate all owned assembly, scratch, encoder, durable and pending-GC bytes for that actor. |
| Live snapshots per owner partition | 128 | `listing_limit`; aggregate across actors admitted by that partition. |
| Charged bytes per owner partition | 128 MiB | `listing_limit`; aggregate all owned assembly, scratch, encoder, durable and pending-GC bytes for that partition. |
| Measured replicated/cache storage multiplier | only actual replicated/cache storage copies permitted by the owner, measured | Never assembly; an explicit reviewed owner change, not an admission escape. |

**What counts.** Charged state is every owned byte the owner must keep for the snapshot: canonical identity and ordering keys, actor/origin/generation and cursor bookkeeping, indexes, manifest, every durable chunk, every pending-GC chunk, and all live application assembly, scratch, encoder/serialization and bounded SDK/write-staging buffers. The 1 MiB logical bound is the UTF-8 byte length of the canonical snapshot state, not rune count and not a claim that 1 MiB is the total allocation. Physical copies count separately; identical content is never one shared allocation.

**Copies are real allocations.** The durable chunks, in-memory assembly buffer, encoder/serialization scratch, bounded SDK/write staging and any cache/materialisation copy are simultaneous owned allocations. Each `BUILDING` snapshot therefore atomically reserves **one count and 4 MiB of the same actor/partition byte ledger before any allocation**. That reservation bounds its simultaneous owned assembly, encoder, bounded SDK/write staging and retained chunk/manifest/index/cursor allocation. Every allocation has a named owner and debits the remaining reservation; no uncapped SDK cache or lazy materialization is permitted. Construction writes bounded chunks. A measured or platform copy outside the 4 MiB is never assumed free: it is either inside the ledger or it is an actual replicated/cache storage copy covered by a separately specified, measured multiplier that the owner permits; the multiplier never covers assembly. If the concrete SDK cannot meet this envelope, admission fails `listing_limit` until a reviewed accounting design exists. The bound is not claimed without measurement.

**Conservative availability tradeoff.** Because the reservation consumes the actor's 4 MiB ledger, an actor with existing charged snapshot bytes can be refused a new build until explicit close, expiry or reclamation frees capacity. That is a truthful `listing_limit` resource refusal, not silent data truncation. The count cap remains 4, but it is not a promise that four maximum-size builds can run concurrently. This narrower availability is intentional; no smaller identity or page cap is introduced.

**Reservation before allocation.** One transaction over the partition and actor documents reserves the count and bytes atomically before any assembly or chunk write. It fails `listing_limit` if either the count or byte budget would be exceeded. Concurrent first pages cannot over-admit through a check-then-write race because the reservation is a transaction on the same actor/partition counters. Expired snapshots are reclaimed before a new admission.

**Assembly and seal.**

- Candidate references and frozen order are written as chunks of at most 256 KiB; the manifest is at most 64 KiB; the assembled canonical state is at most 1 MiB; there are at most 8 chunks. Every buffer and chunk write stays inside the 4 MiB reservation, and a non-ASCII snapshot is measured by actual UTF-8 bytes plus encoder overhead, not rune count.
- The frozen order is snapshot `openedSequence` descending, then ascending canonical destination identity; never-opened eligible copies have no sequence and sort last, in canonical identity order. The order is fixed at seal and is not re-sorted while the snapshot is served.
- Sealing is a second transaction that verifies the measured durable bytes and chunk count against the reservation, verifies the origin/order revisions below, sets `state:"sealed"`, `candidateCount`, `chunkCount`, `bytes` (actual charged durable bytes), `expiresAt = trusted admission ReadTime + 15 minutes`, and retains the live count. Only after the assembly/encoder/write-staging buffers are actually dropped and a verifier confirms no live assembler can hold them is the unused portion of the 4 MiB reservation released; the durable manifest, chunks, indexes, cursor and owner metadata remain charged at their actual canonical accounting.
- Publication happens only after transactional verification. There is no in-memory counter, per-process partition or application cache that can drift from the durable values, and no unbounded query, `GetAll` or in-memory duplicate map hidden under an SDK/cache label.

**Coherent revision and restart.** Candidate membership and actor order are frozen at one admitted storage revision, not at whatever a mutable scan happened to see.

- Four durable revision inputs gate publication: `partition.generation` (index-format/migration generation), the bucket's `legacyRevision`/scan state, the origin's `membershipRevision`, and the origin-scoped actor order revision at `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/orderRevisions/{actorHash}`. Every mutation transaction bumps the relevant revision in the **same** transaction: a legacy-scan page/completion/exclusion change bumps the bucket `legacyRevision`; pointer insert, `listed`/readiness transition, authoritative terminal retirement and a verified re-index bump `membershipRevision`; every sequence allocation, latest-edge update, or receipt reclamation that changes this actor's latest order for this origin bumps that actor's `orderRevision`. A reversible actor withholding does not bump a shared revision. Revisions are monotonic `uint64`; overflow or an exhausted restart budget is `restart_required`, never a wrap.
- Assembly starts with one read-only transaction (`RunReadonlyTransaction`/`dal.ReadTransaction`; `dalgo2firestore` runs the callback inside the native `client.RunTransaction` at `transaction.go:14–16`, so the SDK transaction snapshot is preserved). At that single read time it reads the generation, the bucket legacy revision and scan state, the origin and its `membershipRevision`, the actor's order revision, the candidate pointers and the actor's destination edges. This is a consistent multi-document read; a later seal is not a substitute for it.
- All provider reauthorization and readiness calls happen **outside** every retrying DB transaction. After they finish, the seal transaction re-reads the same revision values and requires exact equality with the read-time values. Any inequality discards the partial assembly (its chunks remain charged), and assembly restarts from a fresh read-only revision, at most 3 attempts or 5 minutes total. Exhaustion returns `restart_required`; the partial state is marked `unservable` and reclaimed. The owner never seals "whatever the scan saw".
- A sealed snapshot is immutable. A new clone, a genuine reopen, a revocation and an authoritative retirement each bump a revision in their own transaction and therefore cannot mutate a sealed snapshot or its order; they appear only in a fresh listing. Serving-time reauthorization may withhold an item for one actor, but the frozen index and `nextIndex` position keep the remaining order stable, so withholding never repeats or skips another snapshot item.
- A storage generation/migration change invalidates every older cursor and snapshot with `restart_required`; a cursor retry or an emitted-state replay cannot turn a zero-item continuation into `empty` or a complete page.

**Cursor.** At most 1024 bytes, encoding `version, snapshotID, nextIndex, issuedAtUnix` from the trusted server admission sample plus an HMAC-SHA256 tag over those fields, `actorHash`, `originKey` and the snapshot `generation`. The key lives in the partition document, is generated once from `crypto/rand`, is never accepted from a request, and is rotated only when the epoch advances. A cursor whose tag fails, whose snapshot is gone, whose generation differs, whose actor/origin differs, whose key epoch is retired, or which is older than 15 minutes is `restart_required`/`unauthorized` and never a fresh first page.

**Page retry and emitted state.** Page size is fixed at 50. A previous cursor may be replayed: the same frozen index range is re-served (items are reauthorized, so a previously eligible item may now be withheld), and the same `nextCursor` is returned. `nextIndex` advances by the number of frozen candidates examined, never by the number emitted, so a withheld candidate cannot shift another item. The manifest's high-water `(nextIndex, emittedCount)` advances monotonically; a retried page cannot decrement it or change `empty` into a different terminal state. A client that retries a page deduplicates by canonical destination identity; the server never repeats an item at two different cursor positions in one traversal.

**Crash, cancel and reclamation states.**

| State | Charged | Behaviour |
|---|---|---|
| `reserved` | 1 live count + 4 MiB reservation | Reservation committed; no chunks yet; assembly lease starts. |
| `building` | 1 live count + 4 MiB reservation | Chunks/buffers being written; peak owned allocation never exceeds the reservation; never served; lease renewed by the assembler. |
| `sealed` | 1 live count + actual durable bytes; unused reservation released only after buffers are proven dropped | Served until expiry. |
| `unservable` | 1 live count + actual charged bytes pending GC | Fenced; cursors invalid; bytes still charged; no capacity release. |
| `reclaiming` | 1 live count + actual charged bytes pending GC | Chunk deletion in progress; retry-safe; no double reclaim. |
| `reclaimed` | none | Count and bytes released separately and exactly once after deletion is confirmed; cursor stays invalid. |

A `building` manifest older than 5 minutes is marked `unservable` transactionally; its chunks are deleted in bounded batches; a verifier transaction then confirms no chunks remain and performs the single `reclaiming → reclaimed` release. The 4 MiB reservation is released only on normal completion/failure after the assembly buffers are actually dropped, or on lease expiry when no live assembler can still hold them. The durable bytes stay charged until the verifier proves reclamation. Count release is decremented once on `reclaimed`; byte release occurs only after confirmed deletion; neither can be repeated and the `released` flag plus state compare-and-set prevents double-reclaim. A crash at any point leaves the last durable retained state charged and pending-GC charges intact. A failed chunk write never seals; it follows the same reclaim path. A unique, never-reused `generation` makes every cursor of a reclaimed snapshot permanently invalid, and a reused slot never revives an old cursor.

**Rationale and reuse evidence.** Firestore's per-document limit is why the existing setup proof is bounded below 1 MiB by construction (`facade4datatug/github_project_clone.go:13` comment, constants `:16`). `cloud.google.com/go/firestore@v1.26.0/transaction.go:59` shows the SDK default of 5 transaction attempts; the actor-counter retry budget is specified explicitly below rather than assumed. The existing environment-state code already derives a scope binding by hashing a canonical array that includes optional pointers (`facade4datatug/environment_state.go:44`), which is the same technique used for cursor binding.

**Failure behaviour.** A reservation that cannot be sealed is marked `unservable` and reclaimed, never served. A near-4 MiB actor or near-128 MiB partition ledger plus a new 4 MiB assembly reservation is refused `listing_limit` even when the live count would permit it. A page that hits a provider failure is `transient` and does not advance the high-water mark. A snapshot whose chunks fail an integrity check is `restart_required`. There is no fallback that serves an unbounded or partially written snapshot, and no byte capacity is released by an expiry fence alone.

#### REQ: issuance-time

**Decision.** One handle scheme, one trusted Firestore server admission clock, one durable cutoff/epoch rule, and one committing-transaction contract.

- **Handle.** 32 bytes from `crypto/rand`, unpadded base64url, 43 characters. It is an opaque operation identity, not a signed token and not a permission grant; the durable record is the authority and every use reauthorizes. There is no signing key to own, rotate or leak. Rejected alternative: an HMAC-signed payload token; it exceeds the 128-character bound once actor, destination, origin and expiry are bound, and it still requires the durable record for replay and sequence.
- **Uniqueness and collision.** Insert `ext/datatug/trainingCopies/github-v1/openOperations/{tokenHash}` with a create-if-absent precondition inside the issuance transaction. On the astronomically unlikely collision, generate a fresh handle and retry at most 3 times; after that return `transient`. A handle is never reused for another payload. `(actorHash, epoch, ordinal)` is unique by construction; handle uniqueness is stronger and independent of the ordinal.
- **Record.** `openOperations/{tokenHash}` holds `actorID`, `actorHash`, `originKey`, `bucketKey`, `destinationKey`, the sealed full origin and destination refs, `payloadDigest`, `epoch`, `ordinal`, `issuedAt`, `expiresAt`, `state` and, once opened, `sequence`. The raw handle is never stored.
- **Ordinal.** `ordinal` is the actor's monotonic `issuedOrdinal`, incremented in the same transaction as the insert. It is never reset while the account exists and never wrapped. At the counter ceiling the owner refuses `exhausted` unless controlled recovery advances the issuer epoch; no silent reuse of an old ordinal.
- **Payload binding.** `payloadDigest = hex(SHA256(json(["training-copy-open-payload/1", destinationCanonical, originValueCanonical, expectedProofRefOrNull])))`, where `originValueCanonical = ["training-copy-origin-value/1", declaringProjectCanonical, sourceRevisionKind, sourceRevisionValue, sourceReceiptRefOrNull]`. A different payload under the same handle is `conflict`, never "reissued". The origin value includes the revision and receipt; the origin **key** deliberately does not.
- **Trusted clock.** Expiry is evaluated only against the actual server read/admission timestamp of the current strong Firestore transaction, the durable nondecreasing acceptance cutoff and the host-bound database identity/recovery floor. `issuedAt` and `expiresAt` live in that one server domain: a handle's hard expiry is exactly `issuedAt + 24h`, never later and never shortened silently. Application process `now()`, timezone, browser time, an assumed NTP accuracy and any independently calibrated physical UTC-error SLA never decide expiry. There is no backward tolerance window and no safety margin: a round-trip or response delay is not a clock error.
- **Server-time transaction adapter.** Issue, validate, open, refuse, reclaim and advance the cutoff in one narrowly owned adapter over the **same underlying native Firestore transaction**. That transaction reads the partition, operation, actor and cutoff through strong native reads and exposes the actual `DocumentSnapshot.ReadTime`; all required writes commit under that same transaction. The host/cloud composition supplies the real client; the time decision and domain algorithm stay backend-owned. The adapter MUST NOT open a second SDK transaction alongside a DAL transaction, accept a sample captured before a retry or provider call, use a PITR/`ReadTime` override/historical/read-only snapshot or a stale cache, or fabricate a zero timestamp for a missing/absent read. Firestore reads precede writes in the callback. A missing or zero `ReadTime`, a failed read, or an unprovable identity/floor is an explicit transient/fail-closed outcome, never a bootstrap from an invented zero time. Each automatic transaction retry rereads all necessary state and obtains its own fresh server timestamp; no decision from a prior attempt survives the retry.
- **Host-bound database identity.** The database uid comes from the Firestore Admin Database resource for the configured `projects/{project}/databases/{database}`, never from `DocumentSnapshot` or `Transaction.Get`. At composition/startup the host acquires that Admin metadata, verifies the resource name and system-generated uid against the immutable expected deployment identity/recovery floor, and binds that exact client/database configuration for the process lifetime. Admin metadata failure or mismatch fails closed; no unannounced mutable client target rebind is allowed. The same expected identity/floor gates issuance, validation and reclamation. This is a new composition port, not existing Main support, and docs do not deploy a database or clock service.
- **One committing transaction and a typed domain decision.** The transaction callback returns a typed `TimeDecision`/operation decision (proposed names, not shipped APIs) carrying data for `issued`, `opened`, `noteligible`, `expired`, `invalid`, `recovery-needed` or `transient`. The decision is not returned to HTTP until every write required by it has committed successfully. A domain refusal MUST NOT be returned as the callback's error: doing so would roll back the cutoff/failclosed fence. Callback errors are reserved for storage or verification conditions that cannot safely commit and are surfaced outside as `transient`/fail-closed. No provisional decision is published before success, and no decision is retained across a retry; every callback attempt starts with fresh state and a fresh server sample.
- **Algorithm for each issuance/validation attempt:**
  1. Verify the host-bound database resource/uid and externally held recovery/minimum epoch floor against the partition gate, then check the authenticated actor, payload and current live source/destination authority under the existing ordered contract. A missing, corrupt or unprovable trust gate returns `transient` with no sequence and no capability. No provider I/O happens inside a retrying transaction.
  2. Strongly read the partition, operation and actor through that same native transaction and obtain the actual server snapshot `ReadTime`. Use that read's server clock as this attempt's verification point. If the sample is below the durable `acceptanceCutoff`, stage persistent `clockRecoveryRequired`/fail-closed state without lowering the cutoff, and **commit that denial fence** before returning `recovery-needed`/`transient`. There is no backward tolerance, even under five minutes, and no issuance at a guessed or clamped local time.
  3. Otherwise set `candidateCutoff = max(storedCutoff, serverReadTime)`. Stage the new cutoff in this transaction for every outcome that establishes or advances acceptance history, including expiry, refusal and reclamation. Issuance sets immutable `issuedAt = candidateCutoff`, `expiresAt = issuedAt + 24h` exactly in the server domain, plus epoch, actor, payload and nonce, and commits before returning the handle. A client cannot choose, extend or reinterpret either timestamp.
  4. Validation checks `issuedAt <= candidateCutoff < expiresAt`, the exact actor/payload/epoch and unchanged live eligibility before allocating a sequence. At `candidateCutoff >= expiresAt`, stage the expired decision and the durable cutoff/expired fence and **commit it**; allocate no sequence. Same-actor changed payloads conflict and foreign actors remain `unauthorized` with the owner's non-disclosure semantics; no successful projection is emitted on refusal. Every externally returned expiry, retirement or reclamation decision that advances required durable history MUST have committed that history. "The next strong sample will deny" is not a substitute.
  5. Opened operation, sequence, actor latest-order edge and cutoff remain atomic in the same transaction. A same-payload replay retains its original sequence after live reauthorization; a revoked retry returns the owner's `noteligible` with the original sequence and no projection. A first-use refusal carries no sequence. Expiry, retirement or invalid state refuses before any new sequence. A transaction abort/retry reruns all reads and time checks and discards the prior provisional result. A fence-commit failure returns `transient`, claims no expiry/opened/issuance and allocates no sequence; the next request must still establish current verified time.
  6. Cleanup may reclaim per-open data only after a successfully committed cutoff/epoch floor proves the handle cannot be accepted again, with pending-GC charges preserved until the bytes are actually reclaimed. A reclaimed or unknown ID never becomes new issuance. Nonresetting actor sequence/ordinal/exhaustion and bounded epoch state are unchanged. There is no forever per-ID tombstone ledger.
- **Explicit admission boundary.** Expiry is verified at the current attempt's strong transaction server READ/ADMISSION timestamp. A request admitted before expiry may finish committing and responding after expiry. This contract does not claim a final-commit or response deadline, a zero physical UTC-error SLA or post-admission validity. A request whose admission sample is already expired cannot receive a sequence. A delayed commit/response acceptance case records this boundary explicitly.
- **Restart and controlled restore.** Ordinary restart discards every local sample, rereads the durable cutoff and a fresh native server `ReadTime` under the **same** verified deployment identity/epoch, and does not rotate the epoch or lose retry identity. Local process clock or timezone changes have no effect. Backward server metadata below the durable cutoff persistently fences and fails closed. Native Firestore restore creates a NEW database; the configured Admin resource+uid mismatch prevents unintended restored-data acceptance. New-database traffic migration, same-database import, state rewind and signing/epoch rotation require one explicit controlled operation: stop/drain **all** old issuer/validator instances first, hold the service unavailable, monotonically advance the external deployment floor outside the restored collection set, initialize the target partition minimum epoch/recovery identity and a fresh server cutoff, verify the exact resource/uid/floor, then re-enable only matching new instances. Old epochs stay retired permanently, and copied old database rows never lower the external floor. An ordinary application rollout cannot bypass the drain or quietly reuse old target configuration.
- **Epoch.** A token is acceptable only when its epoch is at least `minimumAcceptedEpoch` and the host-bound identity/floor gate matches. Advancing `minimumAcceptedEpoch` retires an epoch irrevocably; an older epoch row may then be deleted, and any surviving token of that epoch is rejected by comparison, not by a per-token tombstone. A retired epoch stays refused after state reclamation, receipt deletion and native restore because the identity/floor gate and the monotonic minimum survive as contract invariants. Issuer rotation is an epoch advance; the cursor HMAC key rotates with it.
- **Reclamation.** Issued-unopened records are deleted after 24 hours plus one hour of grace, and opened receipts after their hard expiry plus grace, but only when a successfully committed cutoff/epoch/identity floor proves the handle can never be accepted again. Pending-GC charges survive a crash and are released only after deletion is confirmed. A replayed reclaimed handle is `invalid_operation`, never `admitted`. Only the actor-destination latest-sequence edge is retained, one per destination; there is no lifetime receipt per repeated open. The original sequence is returned only while the receipt exists.
- **Actor state.** The actor record retains `sequence`, `issuedOrdinal`, live counts and byte counters for the lifetime of the account, even when all are otherwise unused. Emptiness never deletes the counter and never resets order. No browsing telemetry, profile fan-out or cross-actor ordering is stored; actor-specific order never leaks another member's opens. Permanent account deletion follows the rule in `REQ: storage-placement`.
- **Concurrency.** `record_opened` writes, in one trusted transaction: the open record (`issued → opened`, `sequence`), the actor counter (`sequence`, `liveReceipts`), the actor-destination edge (`latestSequence`, canonical destination ref), the per-destination actor edge used by bounded retirement (`ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/destinations/{destinationKey}/actors/{actorHash}`), the origin-scoped `ext/datatug/trainingCopies/github-v1/buckets/{bucketKey}/origins/{originKey}/orderRevisions/{actorHash}` bump and the partition cutoff. The actor counter document is the single serialization point for one actor's order. The DAL retries `Aborted` with jittered backoff for a bounded budget of 10 attempts; after that it returns `transient`, and every retry uses the same fresh-read/fresh-time rules above. The same handle retried later still returns its original sequence if it committed, or allocates exactly one new sequence if it did not. Provider calls happen outside the retrying transaction.
- **Exhaustion and budget.** When `sequence` would exceed `9007199254740991`, refuse `exhausted`, write nothing and never wrap. At most 256 issued-unopened handles per actor; beyond that, `open_limit`. Expiry and reclamation reduce the count.

**Rationale and reuse evidence.** `githubauth4datatug/provider.go:819` already generates URL-safe random tokens with `crypto/rand` for OAuth refresh attempts, so the primitive and its test seam exist. The `Watch` authority code already uses a durable `Revision` with explicit revoke/revive and overflow refusal (`facade4datatug/watch_authority_enrollment_test.go`, `TestWatchAuthorityCapacityRevisionCannotOverflow`), which is the same shape of bounded durable counter used here. The current DAL clock is not sufficient: both the Draft base pins (`cloud.google.com/go/firestore@v1.26.0`, `dalgo2firestore@v0.10.40`) and the accepted Main pins (`v1.29.0`, `v0.10.41`) expose `CreateTime`, `UpdateTime` and `ReadTime` at `document.go:41–58` and `Transaction.Get` at `transaction.go:309`, while `dalgo2firestore` `getter.go:117–148` copies only record data and drops snapshot metadata. The existing `SharedProjectService` `now func() time.Time` and `dal.DB` therefore supply **no** trusted server-time port. The Admin Database resource also is not transaction metadata: its separately acquired resource+system uid is what binds the database identity. These are new narrow adapter/composition dependencies to implement and test later, not existing Main behavior or an executed recovery runbook. Emulator or double-based tests can prove adapter transaction behavior only; they do not prove Google's server-time service, Admin database identity or platform availability. No automatic guarantee is invented against an administrator rolling back both the entire trust-root deployment configuration and the database: if recovery evidence cannot be established, the service is unavailable. The intended operation, IAM and target lifecycle stay explicit; this Draft does not publish a completed recovery runbook from unexecuted design.

**Failure behaviour.** Unknown, foreign, expired, retired-epoch, backward-clock or unrestored-attestation requests fail closed with no sequence and no projection. A duplicate handle with a changed payload conflicts. A committed denial is returned as `expired`/`recovery-needed` even if a later retry samples a lower clock; a failed denial-fence commit returns `transient`, asserts no durable expiry and allocates nothing. A crash before commit allocates nothing; a crash after commit is repaired by the receipt on retry. No path treats an unknown or reclaimed handle as fresh issuance.

### Copy Rules and Phases

#### REQ: copy-rules

**Decision.** The destination copy keeps the existing declarative-only allowlist and adds exactly one exclusion, with everything else unchanged.

- `walkthroughs/` as a path root is excluded from the destination copy **before** ordinary content iteration on the GitHub source path. A source that contains a `walkthroughs/` root must copy successfully with the rest of its declarative content, rather than failing on the first unallowed file. The demo path is a generated archive, so the same rule is enforced at template generation: the generation gate refuses a template archive containing a `walkthroughs/` root, and the two paths cannot drift. The pinned demo template inspected here contains no such root; it contains `scenarios/chinook-customer-coverage-walkthrough.json`, which stays because `scenarios/` is an allowed declarative root.
- The ordinary allowlist roots, safe extensions, metadata exceptions, secret scans, YAML/JSON validation and `32`-file / `600 KiB` clone / `850 KiB` proof / `900 KiB` operation bounds are unchanged (`githubstore4datatug/project_clone.go:19`, `:34`, `:49`; `facade4datatug/github_project_clone.go:15`). The original project/source remains untouched; the walkthrough declaration is always read from the declaring project, never from the clone.
- Target IDs are preserved: copied query, board, check and scenario identifiers are not rewritten. The manifest's `id`, `title`, `access` and `created` are regenerated exactly as today (`facade4datatug/github_project_clone.go:30`), and the runtime declaration remains pinned to the original source commit/tree sealed in the receipt/adjunct.
- Credentials, auth tokens, workflows and executables remain refused: `datatug-project.json` must exist and be valid, and any unallowed file, literal credential, secret-like key or executable extension still fails the copy. A credential reference may be retained only as an inert owner-validated reference; execution always requires independent destination authorization and configuration, and missing secrets are shown as setup required rather than resolved from the original owner.
- `.db` fixtures are **not admitted** in P1. A source containing `fixtures/**/*.db` keeps its current outcome (refused as `invalid`). The existing `.sqlite` allowance under `fixtures/` is a pre-existing opaque-binary exception and is preserved byte-for-byte; widening the opaque-binary surface to a second extension without content inspection would relax the credential rule, and there is no native consumer or template evidence for `.db`. The only admissible future form is a reviewed bounded admission in P3 with an explicit size ceiling, no execution and an owner-declared fixture manifest; that form does not exist today. No silent destructive sanitation or connection-copy transformation is introduced without an explicit codec/owner rule and tests.

**Rationale and reuse evidence.** The allowlist currently fails closed on the first unallowed name (`githubstore4datatug/project_clone.go:54`), so a `walkthroughs/` root is a hard failure rather than an exclusion. Excluding it is the smallest change that keeps the safety boundary intact. The demo archive is a separate, generated path with an exact file-count check (`template4datatug/demo_project.go:131`), which is why the template gate — not the runtime allowlist — is the correct place to prevent drift. The inspected demo manifest uses `.sqlite` for fixtures, which is the evidence that `.sqlite` is the established form and `.db` is not.

**Failure behaviour.** A refused file still refuses the whole copy; there is no partial destination. A `walkthroughs/` root never refuses the copy and never reaches the destination. A `.db` file refuses the copy with the existing `invalid` taxonomy. A partial or unavailable copy is never `ready`; omitted assets produce explicit unavailable targets, not original-source fallback.

#### REQ: phase-allocation

**Decision.** P2–P6 remain mandatory and explicitly unavailable.

- P1 delivers no Apps client, no switcher UI, no prefetch suppression proof and no browser lifecycle proof. The server contract is safe under prefetch (issuance allocates no order), but the claim "hover does not count as an opening" is only proven by P2's genuine-navigation lifecycle.
- P2 owns the owner's selection precedence (this tab's returned clone once ready/authorized/origin-matching, then the first eligible fresh-list item, then the explicit Clone action), full switcher pagination, authentication/source/project-generation cancellation of pending answers and private targets, and preservation of `DemoProjectContinuationService`. P1 supplies only the server seams those behaviours consume.
- Space (P4) and local (P5) copies require their own storage and identity contract. This artifact's GitHub-only acceptance is a P1 constraint, not a product decision that Space or local copies are unsupported.
- P3 owns safe larger copies and any additional source shape, including the `.db` bounded admission above.
- P6 owns integrated browser/provider acceptance. No phase in this artifact adds cohort, result, export or email functionality.
- No final Feature status or completion claim may rest on P1 alone.

**Rationale and reuse evidence.** The owner's store-row and phase tables require every row and every phase; removing Space/local or P2–P6 scope would shrink approved product scope. The backend already distinguishes read from paid write (`github_project_access.go:66` vs `:34`), which is the boundary P2 must prove on the client. The owner's `selection-and-continuation-boundaries`, `store-row-coverage` and `demo-continuation-preserved` `TC-AC`s are mapped above to P2/P4/P5/P6 and are not waived by P1.

**Failure behaviour.** A client that calls a P1 route from a Space/local journey receives the explicit P1 refusal (`unsupported_store`/`unsupported_source`), never a silent reinterpretation as a GitHub copy.

## Acceptance Criteria

Acceptance criteria are future implementation acceptance targets. They are not evidence that any of this exists today. Each names the observable HTTP/storage outcome. Each is testable without claiming that the implementation exists.

### AC: list-enumeration

Scenario: coherent bounded pagination with concurrent mutation
Given an actor who can read a declaring GitHub project with 120 eligible same-origin copies, a first page of 50, and concurrent creation, genuine reopen and revocation during assembly and between pages
When the actor pages through `list` with the returned cursors
Then every copy that was eligible at snapshot seal and is still source-readable, destination-readable, destination-writable and ready when served appears exactly once in frozen order, a revoked copy is withheld without identity leak, a new clone or later reopen appears only in a fresh listing, a revision change during assembly restarts assembly and never seals a mixed membership/order view, a later reopen between pages does not reorder the sealed snapshot, no page exceeds 50 items, `nextCursor` is present exactly while the frozen traversal is not exhausted, a page whose examined candidates were all withheld is `ok` with empty `items` and a cursor, a final zero-item page after earlier results is `ok` with no cursor, an origin that never emitted an eligible item and has a complete scan is `empty` with `completeness: complete`, and an origin with unverifiable legacy candidates never reports `empty`. An expired snapshot returns `restart_required`, an incomplete legacy scan returns `listing_limit`, and neither is presented as complete.

### AC: list-refusal-nondisclosure

Scenario: foreign actor, provenance exclusions and transient failure
Given an actor who cannot read the declaring project, an authorized actor with one unverifiable legacy candidate, and a simulated provider failure
When the first actor calls `list` for an origin that exists and for one that does not, the second actor reads a page, and a page hits the provider failure
Then both first-actor calls receive the same 403 `unauthorized` envelope with no items, cursor, count, identifier or completeness field; an anonymous caller receives 401 `unauthorized`; an authorized actor with no eligible clone receives `empty` with `completeness: complete`; an unimplemented declaring store receives `unsupported_store`; `unsupported_provenance` is reachable only after the declaring-project read check succeeds; the exclusion appears only as `completeness: "provenance-exclusions"` with no excluded ID, title or count; the provider failure is `transient` 503 and never `empty` or a truncated complete page; none of these outcomes is presented as another; and no `unsupported_provenance` or exclusion is used to probe another actor's copies.

### AC: open-issuance-no-order

Scenario: lost admission response
Given a ready eligible destination
When admission succeeds and its response is lost, the client calls admission again, and the first handle is never used
Then no sequence is allocated by either admission, the listing `openedSequence` for that destination is unchanged, the abandoned handle expires, and a genuine later entry obtains a different handle and the next sequence.

### AC: record-order-idempotency

Scenario: retry, genuine reopen, conflict, foreign actor and 100 concurrent opens
Given one actor who opens A with `op1`, then B with `op2`, then retries A with `op1`, later genuinely reopens A with a fresh `op3`, presents `op1` from a different actor, sends a changed payload under `op3`, concurrently records 100 distinct genuine handles with bounded retries, and has one transaction attempt forced to abort and retry
When every request is processed
Then B remains the most recently opened destination after the `op1` retry, the retry returns A's original sequence with no increment and a current projection, `op3` gives A a newer sequence while `op1`/`op2` receipts are unchanged, a retry of `op3` still returns the `op3` sequence, a concurrent same-handle same-payload burst allocates exactly one sequence, the changed payload returns `operation_conflict` with no sequence, the foreign actor receives `unauthorized` with no disclosure, the forced retry rereads all state and obtains its own fresh server time with no provisional decision leaking, and the 100 genuine opens across multiple destinations receive 100 distinct strictly increasing sequences with no duplicate, loss or regression, each durable receipt matches its returned sequence, and no result depends on client clocks. `openedSequence` in a fresh list reflects A's `op3` order.

### AC: token-expiry-epoch

Scenario: server admission clock, committed denial fences, rollback, retry, restore, retirement and reclamation
Given an issued handle with a 24-hour hard expiry in the Firestore server domain; a same-UID actor whose process clock rolls back by less than five minutes, then by more than five minutes, then changes timezone; sparse strong server samples at 23h55 and 24h01 while the process clock reads 23h57; a forced transaction retry; an expiry denial whose cutoff commit succeeds followed by a later server sample at 23h59; a denial/failclosed fence whose commit fails; a crash after commit before the response; a cleanup racing a deny/open; an ordinary restart under the same verified deployment epoch; a new-database-uid restore; a same-database import; an old process still running during a controlled transition; a retired issuer epoch; an unknown handle; a reclaimed hard-expiry receipt; an original-sequence replay and a genuine reopen; 100 concurrent genuine opens; a delayed commit/response admitted before expiry; and a sequence counter at `9007199254740991`
When each request is processed through the trusted transaction
Then process-clock rollback and timezone changes have no effect on eligibility; the sparse 24h01 server sample expires the handle even though the local clock reads 23h57; a forced retry obtains its own fresh `ReadTime` and a provisional decision from the aborted attempt never leaks; once a 24h01 denial commits its cutoff, a later 23h59 sample remains denied by the durable cutoff and failclosed state, with no resurrection; a failed denial/failclosed fence commit returns `transient`, asserts no durable expiry and allocates no sequence; a crash after commit makes the retry return the same committed denial/expiry outcome; cleanup racing the deny/open cannot revive or reissue; an ordinary restart under the same identity/epoch retains retry identity and does not rotate the epoch; a new-uid restored database fails the Admin resource/uid/floor gate for both issuance and validation; a same-database import or state rewind requires the full stop/drain, external floor advance, fresh partition cutoff and exact identity verification, all old processes are blocked from serving during the transition, and the old epoch stays retired; a reclaimed hard-expiry receipt makes the old handle `invalid_operation`, never fresh issuance; the in-window same-payload retry returns the original sequence after live reauthorization while a genuine reopen gets a newer sequence; 100 concurrent genuine opens receive 100 distinct strictly increasing sequences with no duplicate, loss or regression; a request admitted before expiry may commit/respond after expiry but never allocates a post-expiry sequence; and exhaustion returns `exhausted` with no wrap and no order reset.

### AC: create-expectation-compat

Scenario: cross-repository creation, version-2 compatibility and replay conflict
Given the existing version-2 create bytes, a pinned source `datatug/backend/training-source@main` at commit C and tree T, and a destination `acme/training-copy/imported@copy-main` with a different repository, folder, branch and head
When the destination is created with an absent-transport expectation, again with a `cloud` expectation under a different operation ID, replayed under the same operation ID with the same expectation, and replayed under that ID with a different expectation, source pin, branch or destination
Then the cross-repository/folder/branch copy succeeds independently of the source form; the original project is unchanged and copied asset IDs are identical; a caller-supplied origin, writable flag or provenance field is rejected as unknown and never recorded as authority; the version-2 digest, replay and receipt bytes are unchanged and a version-2 request obtains no training-copy provenance; the two expectation-bearing creations produce distinct version-3 digests, distinct full `originKey` values and distinct provenance while sharing only the coarser bucket; the same-ID same-expectation replay is stable; adding, removing or changing the expectation, source pin or destination under an existing operation ID returns `conflict`; an incomplete or unverifiable source pin returns `invalid`/`source_too_large`; and a failed destination admission writes no source provenance.

### AC: identity-rename-alias

Scenario: canonical identity, presence and rename
Given a pinned source with canonical `repo@org@folder`, candidate clones with the same repository/folder but a different branch, a different Space, a different `projectApi` transport, or `spaceID`/`projectApi` present versus absent, a GitHub `github`/`github.com` alias, a conflicting embedded ref, and a legacy receipt lacking transport evidence
When the owner normalizes and compares origins
Then only the candidate with every normalized `declaringProject` field and presence bit equal is eligible; each other candidate is excluded; the absent and `cloud` origins have different `originKey` values even though they share a bucket; the branch-different candidate is not eligible; the conflicting embedded ref is rejected rather than canonicalized; a legacy receipt without transport evidence is not offered and yields `provenance-exclusions` in a listing (or `unsupported_provenance` when it is the requested destination's own unverifiable provenance), never inferred absence; a verified rename resolves the new provider name live to the stored canonical address without changing the ref, and an old provider name is accepted only through the owner-published mapping; and no ID is lowercased, branch stripped, Space invented, `spaceID` added to a GitHub/local ref, `projectApi` combined with `spaceID`, or display URL compared. The ref validator also accepts a local+branch ref and a Firestore shared ref, rejects local-without-branch, arbitrary transport, `spaceID`+`projectApi` and a non-shared `spaceID`, accepts `cloud` only on GitHub and `local` only on a non-GitHub/non-Firestore store, and introduces no opaque transport token or ambient Space.

### AC: snapshot-budget-reclaim

Scenario: exact limits, shared-ledger assembly, concurrent reservations, crashes and double reclaim
Given one actor with four live snapshots already charging its 4 MiB ledger, a near-4 MiB retained state plus a new 4 MiB BUILDING reservation, a fifth concurrent first page, two concurrent builders that would over-admit the actor or partition ledger, a second actor at the partition's 128-snapshot and 128 MiB ceiling, a snapshot exactly at the 1 MiB logical UTF-8 boundary with non-ASCII and long identities, a snapshot one byte over, a failed chunk write, a partial cleanup, a crash before mark/unservable/delete/release, a repeated sweeper and a reused slot
When the owner admits, serves, crashes, expires and reclaims enumerations
Then the fifth actor snapshot, the near-ceiling retained-plus-assembly attempt and every over-budget admission are `listing_limit` with no partial snapshot; the cross-actor partition limits are enforced; the exact 1 MiB logical state is admitted and 1 MiB + 1 byte is refused; actual non-ASCII UTF-8 bytes plus encoder overhead are measured and debited, and a new 4 MiB assembly reservation is refused when the actor or partition ledger cannot fund it even if the live count would permit it; no durable chunk, assembly buffer, encoder scratch, write-staging buffer, index/cursor state or pending-GC byte is treated as one shared allocation or allowed outside the ledger; concurrent builders cannot over-admit; a failed chunk write never seals; `unservable`/expired state does not release byte capacity; `unservable`/`reclaiming`/pending-GC bytes stay charged until a verifier confirms deletion; a crash before mark/delete/release leaves the last durable charges intact; count release and byte release are separate and each happens exactly once under state/flag compare-and-set; a retried or repeated sweeper cannot double-release; and a cursor from a reclaimed or reused slot remains permanently `restart_required`.

### AC: storage-authority

Scenario: fresh authorization over a shared candidate, actor refusal and terminal retirement
Given one shared origin-destination candidate that is ready and eligible for members A and B, A then loses source/membership/provider authority or paid destination write, A later regains it, A retries an existing receipt while refused, the destination temporarily loses readiness or its provider is temporarily unavailable, and later authoritative destination-wide terminal evidence (or a genuinely new destination creation after terminal deletion) exists; a legacy scan also observes an A-only refusal
When A and B list and open the candidate, A retries, A recovers and genuinely reopens, the temporary state recovers, terminal evidence is applied, and the legacy scan runs
Then A's refusal withholds only A's item/operation/projection and returns no projection; B still lists and opens the same candidate with B's original order; no refusal deletes or rewrites the shared pointer, B's edge or `latestSequence`, the origin `membershipRevision`, or A's retained order; A's revoked same-payload retry returns its original sequence with no projection; A's restore makes the same candidate visible again under the same pointer identity and order, and a genuine reopen then advances A's order; a temporary readiness/provider loss is transient or reversibly withheld and remains discoverable for later authorization; only the server-owned authoritative terminal evidence makes the candidate ineligible for every actor, fences the pointer revision once and lets the bounded sweeper reclaim related global state without an all-members transaction, with charged bytes remaining charged until deletion is confirmed; reversing terminal deletion requires a genuinely new destination/provenance identity and never resurrects the old receipt; the legacy scan distinguishes A's refusal/exclusion from global terminal retirement; no actor's refusal leaks or alters another actor's sequence/receipt; and no browser read or write to the global partition or Space provenance adjunct is possible.

### AC: copy-allowlist

Scenario: walkthrough root and fixture compatibility
Given a source project containing a `walkthroughs/` root, an allowed declarative tree and a `fixtures/` directory
When the copy is created
Then the copy succeeds without the `walkthroughs/` subtree, preserves target IDs and the existing 32-file/600 KiB/850 KiB/900 KiB bounds, keeps `.sqlite` fixtures, still refuses `.db` fixtures, credentials, workflows and executables, a 33rd file or a project over 600 KiB is refused explicitly rather than reported complete, credential references stay inert and missing secrets show setup required, and a demo template containing a `walkthroughs/` root is refused at generation rather than at copy time.

### AC: authority-split

Scenario: read versus paid write
Given a copy owned by a Space whose payer's Pro term has ended, a member with current read authority but no current write authority, a destination that moves from `pending_merge` to `merged_ready` and then loses destination write access, and a candidate whose declaring source repository is no longer readable
When that member lists and then admits an open
Then the `pending_merge` destination is never listed, the `merged_ready` destination is listed only while read+write+ready, the same destination is withheld immediately after write revocation **for that actor only** while another eligible member's view and order are unchanged, listing withholds the lapsed-payer copy from that payer (no read-only item is offered) without deleting the shared candidate, admission is refused `unauthorized`/`not_eligible`, the source-unreadable candidate is withheld rather than failing the whole page, proving source read, destination read and paid destination write are independent checks, no unrelated deployment CI is required for readiness, and no earlier generic write-authority return bypasses the replay/eligibility matrix.

### AC: phased-scope

Scenario: retained phases
Given this P1 implementation
When a Space-source, local-source, Apps-switcher or hover-only journey is attempted
Then it receives the explicit P1 refusal or remains unavailable, and no result claims P2–P6, no cohort/result/export/email capability and no GitHub-only final completion. Each GitHub ordinary, GitHub public-demo, Space and local row reports its own copy/provenance/readiness/list/order evidence or an explicit unavailable state; removing a row or treating unavailable as accepted fails. The owner's P2 continuation/switcher/demo-preservation obligations remain open and are not satisfied by P1.

### AC: decoding-strictness

Scenario: duplicate, null, unknown and origin-shape adversaries
Given a valid request body
When the body adds an unknown field, an explicit `null` optional field, a case-variant duplicate name, a non-UTF-8 byte, a body over 7 KiB, a bare project ref where a full origin is required, an oversized proof reference or an invalid `sourceRevision`
Then the request is 400 `invalid` with no storage, provider or issuance effect, and the existing `operationId`/`operationID` alias behaviour is unchanged.

## Rehearse Integration

Executable and stub authoring is deferred by this spec-only scope. No `_tests/` scenario stubs are scaffolded and no Go test, handler stub, DTO, route, config, dependency, Firestore rule or index deployment is created here. The acceptance criteria above are still the testable target: each names an HTTP status, a closed code, a durable record or a bounded observable, and each is intended to be implemented as an emulator/unit/race test in the implementation plan. No application build, emulator run, live provider call or browser run is part of drafting.

## Out of Scope

- Executable stubs, tests, plans, tasks, handlers, DTO code, routes, configuration, dependencies, Firestore rules and index deployments.
- Space copies (P4), local copies (P5), Apps continuation/switcher (P2), safe larger copies and additional source shapes (P3), integrated browser/provider acceptance (P6).
- Cohort, result, export and email functionality.
- Changing any existing route, version-2 request byte, version-2 receipt, existing allowlist, existing limit or existing demo template.
- Upgrading a legacy receipt by inferring a transport default.
- A Backstage companion edit. That is a separate cross-repository stage on its own base, after this backend Draft is reviewed.
- Any implementation that imports or copies a WIP `firestore-root-cutover` file, or that starts before the accepted `GlobalExtensionKey()` API in `REQ: storage-placement` is revalidated.

## Open Questions

None within this feature's design authority. External gates are recorded for the parent and are not design questions awaiting selection:

1. **Approval-stage reviewer gate.** Backend `specscore.yaml` contains project identity only; it has no `gates.specify.reviewers` or publication policy. This Draft stays `Draft`; a future approval stage must supply and run its configured independent reviewer gate. This artifact does not invent a Grade, approval event or reviewer verdict.
2. **Root-cutover API revalidation.** The parent-owned `firestore-root-cutover` lane is accepted Main at `origin/main 196d98df873ce3bf7497a7f887ca517dbff75f96`, which exposes `GlobalExtensionKey()`. `TrainingCopyGlobalKey()` must delegate to that accepted API and define no second key. Before implementation, the exact accepted API is revalidated; the unlanded WIP is neither imported nor assumed as support.
3. **Backstage companion stage.** The owner `datatug/backstage` companion crosslink/selected-transport amendment is a separate stage on its own base after this backend Draft is reviewed. This task makes no Backstage edit.

---
*This document follows the https://specscore.md/feature-specification*
