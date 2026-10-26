---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: GitHub training copy contract (P1)

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/training-copy-github?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/training-copy-github?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/training-copy-github?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/training-copy-github?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Draft native backend contract for GitHub training copies: closed wire, canonical identity, version-3 create expectation, authoritative admission, durable snapshot/index/issuance storage and observable refusal and concurrency behaviour. This stage creates no runtime behaviour; it fixes the decisions an implementer would otherwise invent, so a later Plan and implementation can be reviewed against testable requirements.

The contract preserves the existing creation route and version-2 request bytes. It adds one optional versioned create field, three future routes and one global server-only storage partition. Space/local copies, the Apps continuation/switcher and the integrated browser/provider journeys remain mandatory later phases and are unavailable until those phases land.

## Problem

The product owner contract requires a signed-in visitor to create a training copy from a declaring GitHub project, complete the existing setup/merge flow, enter the ready authorized destination, and later resolve the same-origin copy or select another eligible copy. The backend today can create a paid Space-owned GitHub project and reconcile its setup PR, but it has no way to enumerate same-origin copies, no idempotent notion of "this navigation was opened", and no create-time evidence that distinguishes two identical GitHub source bodies with different transport selections. The existing pending-setup query is actor-filtered recovery metadata capped at 50; the capabilities route is a per-project probe; neither is an exhaustive, authorized enumeration.

Without a concrete native contract, an implementer must invent wire strictness, project identity under repository rename, a cross-Space ordering counter, snapshot budgets, token lifetime and clock behaviour. Those are exactly the places where a plausible implementation would silently leak a foreign actor's copy, double-count one navigation, or claim completeness it does not have.

## Scope and Phase Allocation

- **P1 (this feature)** — GitHub source/destination wire, identity, create expectation, storage, snapshots, issuance, copy rules, refusal semantics. Drafted here; no runtime behaviour.
- **P2** — Apps genuine source/access continuation, issued-open lifecycle, switcher pagination and B/C journey proof. Retained and mandatory; explicitly unavailable until P2 lands.
- **P3** — Safe larger copy and additional source shapes. Retained and mandatory; explicitly unavailable.
- **P4** — Space copy. Retained and mandatory; explicitly unavailable.
- **P5** — Local copy. Retained and mandatory; explicitly unavailable.
- **P6** — Integrated browser/provider acceptance. Retained and mandatory; explicitly unavailable.

P1 is not a complete GitHub-only Feature claim. A reviewer must not read this artifact as "the training-copy product is done". No cohort, result, export or email functionality is introduced by any phase described here.

## Evidence Base

This section records what was inspected, at which exact revisions. It is source observation, not acceptance evidence: acceptance is the `## Acceptance Criteria` section.

**Backend.** `datatug/backend` at `6d6ef3f090cb36220332a88614161cb04a7f14ce` (the assigned worktree's base and HEAD). Repository instructions were rechecked: this checkout has no root `AGENTS.md` or `CLAUDE.md`. All source paths below are relative to this revision.

**Cloud.** `datatug/datatug-cloud` at `ecf7d282d835ccd71be6ed033357d64acfb3f02e`. Read-only reference. `internal/datatug/project_routes.go:28` and `:34` compose the paid project service; `:50` keeps domain state and algorithms in the backend.

**Core.** The brief's anchor `7dc8202859c357488d12b119e63239bbf1263f75` exists in the local clone. The clone's current `main` is `30d63d2d21a4514e8d942aad975297883e260fb3` ("feat(walkthrough): admit narrative catalogues and reference closure"), which is newer and touches `pkg/walkthrough`. Anchors never override accepted newer state; the only Core facts this contract depends on are `pkg/dto/project_ref.go:6` (two-field `ProjectRef`) and `pkg/dto/environment_state.go:6` (`EnvironmentScope` with `*string` presence fields and a canonical array digest), which are unchanged by that newer work.

**Normative owner text — unavailable.** The brief names Backstage `0950eed8639f88066b742f58b281da01817cfff4`, `spec/features/project-walkthroughs/training-copy-contract.md`. That object is not present in the local `sneat-co/backstage` clone, not reachable after `git fetch origin`, and not present on `origin/main`; an explicit fetch of the SHA fails with `upload-pack: not our ref`. No local checkout or fleet worktree contains that path. The owner semantics used below are therefore the reviewed private proposal's characterisation, not the owner's own words, and this artifact cannot quote exact owner text. The parent must supply or repair that pin before the planned Backstage companion crosslink stage; this gap does not block drafting the backend-native contract, but it does block any claim that this contract matches unread owner text.

**Approved roots.** `sneat-go-core@v0.71.12-0.20261025214652-ce7b9b5224b8` (the version pinned by `go.mod:27`), `firestorepolicy/root-collections.json`: `approvedRoots` includes `ext`, `spaces`, `users`; `legacyRoots` includes `datatugGithubProjectLocators` and `datatugGithubProjectCreateOperations`.

**Active lane dependency.** The `firestore-root-cutover` lane (backend worktree at `integration/firestore-root-cutover`, unlanded at drafting time) moves those legacy roots under `ext/datatug` and adds `models4datatug.GlobalExtensionKey()` (`ext/datatug`, `models4datatug/global_extension.go:7` in that worktree). This feature's global partition lives under the same approved `ext` root and must use that one global key factory once it lands; defining a second global key would fork ownership.

**Alternatives and reuse evidence** are recorded inside each requirement rather than in a separate list, so that every decision keeps its rationale next to the mechanism it justifies.

**Contract examples.** Four versioned example documents sit directly in this feature directory: `contract-v1-refs.example.json` (valid and adversarial refs and expectations), `contract-v1-wire.example.json` (closed list/open/record bodies, including the zero-item continuation and exhausted cases), `contract-v1-digest-vectors.json` (the unchanged version-2 bytes and digest, both version-3 expectations and the derived keys) and `contract-v1-CHECKSUMS` (their SHA-256). The digest vectors were produced by a throwaway Go program that reproduces the unchanged version-2 encoder and then re-verified from the written files, including the check that the absent-transport and cloud-transport version-3 digests differ while the origin key is shared. They are examples, not executable fixtures and not implementation.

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

#### REQ: wire-list

**Decision.** Add `POST /v0/datatug/projects/training_copies/list`, facade `ListTrainingCopies`, contract type `TrainingCopyListRequest` / `TrainingCopyListResponse`.

Request is exactly `{"declaringProject": <TrainingCopyProjectRef>, "cursor"?: <string>}`. `cursor` is at most 1024 bytes; an unknown, malformed, foreign or expired cursor is a refusal, never a fresh first page.

Success is HTTP 200 with one of exactly three bodies:

```json
{"outcome":"ok","items":[<item>,...],"completeness":"partial","nextCursor":"<cursor>"}
{"outcome":"ok","items":[<item>,...],"completeness":"exhausted"}
{"outcome":"empty","items":[],"completeness":"exhausted"}
```

`<item>` is exactly `{"destinationProject":<TrainingCopyProjectRef>,"origin":<TrainingCopyProjectRef>,"readiness":"ready","openedSequence"?:"<decimal>"}`. `readiness` is the closed literal `ready`: copies that are not ready are withheld and never emitted with a different value. `openedSequence`, when present, is a canonical decimal string in `1..9007199254740991` and is the sequence of the latest open this actor recorded for that destination.

The continuation rules are normative, because the private proposal's earlier ambiguity was the reason for the revision:

- `nextCursor` is absent if and only if the snapshot traversal is exhausted.
- A page that scanned candidates, emitted nothing because every scanned candidate was withheld, and has more candidates left is `ok` with `items: []`, `completeness: "partial"` and a `nextCursor`. It is a continuation, never terminal.
- `empty` is reserved for a supported, authorized, exhausted traversal that has emitted no eligible item anywhere in the snapshot. It never carries `nextCursor`.
- A final page that scans the remaining candidates, emits nothing, and follows earlier pages that did emit stays `ok` (with `items: []`, `completeness: "exhausted"`), because the high-water emitted state is durable.
- A candidate that lost authorization or readiness between pages is withheld: no identifier, no error code per candidate, no count, and the cursor never moves backwards.
- A provider or storage failure while serving a page is the terminal `transient` outcome; the cursor is not consumed and the client may retry the same cursor. A refused candidate is not a failure of the page.

Terminal codes and HTTP mapping are closed: `unauthorized` 403 (authenticated but the actor cannot currently read the declaring project, or the declaring project is not resolvable for this actor), `unsupported_store` 400 (a `storeId` other than `github.com`), `unsupported_provenance` 409 (the actor can read the declaring project, but the origin or candidate has no verified P1 provenance), `listing_limit` 409 (the origin exceeds a discovery bound), `restart_required` 409 (epoch/floor/cursor generation no longer acceptable), `transient` 503 (provider or storage failure). Unauthenticated requests are 401 with `unauthorized`. Foreign-actor requests therefore receive the same 403 surface as a nonexistent origin; provenance-specific codes are reachable only after the declaring-project read authority check succeeds, so they cannot be used to probe for an origin's existence.

**Rationale and reuse evidence.** The existing pending-setup query is explicitly actor-filtered recovery metadata capped at 50 with `Truncated` (`facade4datatug/github_project_status.go:27`, `:59`, `:116`) and must not be reused as an exhaustive listing. There is no existing listing route to extend: `api4datatug/routes.go:84` is pending-setups and `:92` is a per-project capability probe (`api4datatug/http_github_project_capabilities.go:14`). A POST body is chosen over a GET query because the declaring project is a structured five-field object, not a single path-compatible string, and because the existing codebase validates reserved query parameters strictly (`api4datatug/http_environment_state.go:91`). The envelope deliberately omits counts so that a withheld candidate is not disclosed by arithmetic.

**Failure behaviour.** No snapshot is created on a request that fails decoding, authentication or declaring-project read authority (the authority check precedes reservation). A page-level `transient` leaves the snapshot and cursor usable. A cursor for a snapshot that has been reclaimed or whose generation is no longer accepted returns `restart_required`, never a partial page.

#### REQ: wire-open-admission

**Decision.** Add `POST /v0/datatug/projects/training_copies/open_admission`, facade `AdmitTrainingCopyOpen`, returning `openOperationId`.

Request is exactly `{"destination": <TrainingCopyProjectRef>, "expectedOrigin": <TrainingCopyProjectRef>, "expectedProofRef"?: <string>}`. `expectedProofRef`, when present, is 1..256 bytes of opaque owner evidence and must equal the sealed receipt reference for that destination.

Success is HTTP 200 `{"outcome":"admitted","projection":<item>,"openOperationId":"<43 chars>"}`. The projection is the currently reauthorized item, not a stored success flag. `openOperationId` is 43 characters of unpadded base64url (32 random bytes; the same primitive as `githubauth4datatug/provider.go:819` `randomURLToken`).

Refusals are closed: `not_eligible` 409 (destination exists and is readable by the actor but is not a ready, provenance-verified training copy), `unauthorized` 403 (the actor lacks current destination write authority, or cannot read the declaring project), `unsupported_provenance` 409 (verified origin does not match the sealed provenance, including a legacy or ambiguous receipt), `transient` 503 (provider or storage failure), and `open_limit` 409 (the actor's live issued-open budget is exhausted).

Admission **allocates no order**. It persists one issuance record and increments the actor's issued ordinal. It does not touch the actor's sequence counter, does not create an opened receipt and does not appear in any listing's `openedSequence`.

**Rationale and reuse evidence.** Existing `POST /v0/datatug/projects/capabilities` is a read probe and issues nothing (`api4datatug/http_github_project_capabilities.go:14`); the create operation ID is a creation saga key (`models4datatug/github_project.go:93`) and must never be reused as an open key. Keeping admission order-free is what makes a lost admission response harmless: the client simply calls admission again and the abandoned handle expires without changing any sequence. A hover or prefetch can at worst obtain an unused handle.

**Failure behaviour.** A lost response after a successful admission leaves an issued handle that expires after 24 hours and is reclaimed at 25 hours; no order, listing position or sequence changes. Repeating admission for the same navigation yields a new handle because the server cannot distinguish a retry from a new navigation; that is safe precisely because admission is order-free. Only `record_opened` (below) changes observable order, and only for a genuine later entry proven by P2.

#### REQ: wire-record-opened

**Decision.** Add `POST /v0/datatug/projects/training_copies/record_opened`, facade `RecordTrainingCopyOpened`.

Request is exactly `{"openOperationId": <string>, "destination": <TrainingCopyProjectRef>, "expectedOrigin": <TrainingCopyProjectRef>, "expectedProofRef"?: <string>}`.

Responses are exactly:

```json
{"outcome":"opened","sequence":"<decimal>","projection":<item>}
{"outcome":"not_eligible","sequence":"<decimal>"}
```

The second body is permitted only when a same-actor, same-payload receipt already exists: it reports the original sequence for a copy that was opened and has since lost eligibility. A first-time refusal for an ineligible destination is the HTTP 409 `not_eligible` error envelope with no sequence.

Terminal codes: `invalid_operation` 404 (unknown handle, or a handle belonging to another actor; deliberately indistinguishable), `operation_expired` 409 (past hard expiry or below the accepted epoch floor), `operation_conflict` 409 (same handle, different destination/origin/proof payload), `unauthorized` 403 (current destination write authority lost), `not_eligible` 409, `exhausted` 409 (sequence space exhausted), `transient` 503.

Verification order is fixed, and a later step is never evaluated after an earlier refusal: (1) authenticated request context, 401; (2) strict decode and bounds, 400 `invalid`; (3) hash the handle and read the open record, 404 `invalid_operation`; (4) actor match, 404 `invalid_operation`; (5) epoch, floor, cutoff and 24-hour expiry, 409 `operation_expired` or `restart_required`; (6) payload digest, 409 `operation_conflict`; (7) sealed origin and destination equality, 409 `operation_conflict`; (8) destination readiness and version-3 provenance, 409 `not_eligible`; (9) current destination write authority, 403 `unauthorized`; (10) the sequence transaction, 409 `exhausted` or 503 `transient`. Because the actor check precedes provenance and eligibility, a foreign handle can never reveal whether its destination exists or is eligible.

Semantics:

- Same handle and same payload, first call: reauthorize, allocate the next actor sequence in one transaction, write the opened receipt, and return it.
- Same handle and same payload, later call: return the original sequence. The projection is recomputed under current authority; if eligibility is gone, return `not_eligible` with the original sequence.
- Same handle, different payload: `operation_conflict`, no sequence, no projection.
- Different handle, genuine later entry: a new sequence. Reopening advances order.
- Foreign actor: `invalid_operation` with no disclosure of existence.

**Rationale and reuse evidence.** The environment-operation code in this repository already models a receipt with `PayloadDigest`, `AcceptedAt`, `ReplayUntil` and a status (`datatug-core@30d63d2` `pkg/dto/environment_state.go:66`), and treats a changed payload as a conflict. This contract reuses that shape of reasoning without reusing that store. `sequence` is a decimal string because JSON numbers cannot represent the full `1..9007199254740991` range without client-side precision assumptions.

**Failure behaviour.** `transient` leaves the handle issued and unopened; the client may retry the same handle. A crash after the receipt transaction commits is invisible to the client: the retry reads the receipt and returns the original sequence. A crash before commit leaves the handle issued and allocates no sequence.

#### REQ: wire-decoding

**Decision.** Decoding is strict and shared by all three routes plus the additive create field:

- Reject unknown fields at every depth (`DisallowUnknownFields` alone is insufficient for nested raw objects; the existing create decoder at `api4datatug/http_github_project_create.go:173` is the model).
- Reject an explicit JSON `null` for every field, including optional ones. Absence is expressed by omission, never by `null`. This is what makes "absent" and `"cloud"` distinguishable claims.
- Reject duplicate decoded names case-insensitively, including alias pairs such as `cursor`/`Cursor` and `operationId`/`operationID`. At most one spelling of `operationID` remains accepted for the existing create route, preserving current behaviour.
- Reject non-UTF-8 input and any control character in a string field other than the fields whose existing validators already permit them.
- Reject oversized bodies before decoding (7 KiB), oversized cursors (1024 bytes), oversized `openOperationId` (exactly 43 base64url characters) and oversized identifiers.

**Rationale and reuse evidence.** The current create route is already stricter than default JSON: it scans raw members for the `operationId` alias and then applies `DisallowUnknownFields` (`api4datatug/http_github_project_create.go:173`, `:189`). Extending that pattern keeps one decoding discipline. Without an explicit null rejection, `{"projectApi":null}` would decode to the same Go value as omission and silently forge the "absent transport" claim on which the version-3 digest depends.

**Failure behaviour.** Any decoding failure is HTTP 400 `invalid` with no side effect. The create route keeps its existing error taxonomy (`invalid`, `source_too_large`, `unauthorized`, `conflict`, `outcome_uncertain`, `service_evidence_unavailable`).

### Identity and Creation

#### REQ: create-expectation

**Decision.** Keep `POST /v0/datatug/projects/create_project?store=github.com` and every existing request field and alias. Add one optional top-level field, `trainingCopySourceExpectation`:

```json
{"schemaVersion":1,"declaringProject":{"storeId":"github.com","projectId":"repo@org@folder","projectApi":"cloud","branch":"main"}}
```

Closed rules:

- Available only when the pinned `source` object is present. With a template-only/demo request it is `invalid`.
- `schemaVersion` is the integer `1`; any other value is `invalid`.
- `declaringProject` is a `TrainingCopyProjectRef` (next requirement) with `storeId` exactly `github.com` and `spaceID` absent. `spaceID` present means a Space store and is refused as `unsupported_source` (400); `projectApi` may be absent or `cloud`, and `space`/`local`/any other value is `unsupported_source`.
- `branch` must be present and equal to the admitted `github.branch` and `source.branch`. Because the existing request already requires a nonempty `github.branch`, omission is a conflict, not an unknown.
- The expectation never becomes origin authority. It is compared input: the server independently resolves and pins the repository, and only verified evidence is sealed.
- Embedded and explicit references must agree: `source.repositoryID/owner/name/folder/branch` must equal `github.repositoryID/owner/name/folder/branch`, and `source.commit` must equal `github.expectedBranchHead`. A mismatch is `invalid`. (This cross-check is newly required for expectation-bearing requests; see the external finding below.)

Version-3 digest: when the expectation is present, the request digest is

```text
v3 = hex(SHA256(json(["github-shared-project-create/3", v2Hex, expectationCanonical])))
v2Hex = GitHubSharedProjectCreateDigest(...)   // unchanged function, unchanged bytes
expectationCanonical = ["training-copy-source-expectation/1", storeId, projectId, presenceMask, spaceIDOrNull, projectApiOrNull, branchOrNull]
presenceMask = 1*spaceIDPresent + 2*projectApiPresent + 4*branchPresent
```

`expectationCanonical` is embedded in the version-3 material as a JSON array value, not as a string. Times in any digest material are Unix seconds. Using the unchanged `v2Hex` as a component guarantees by construction that no existing version-2 byte string, alias, replay or receipt changes.

Receipt schema version 3 adds one immutable adjunct, written in the same reservation transaction:

```json
{"schemaVersion":1,"receiptRef":"<64 hex>","originKey":"<64 hex>","repositoryID":123,
 "folder":"datatug","canonicalProjectId":"repo@org@folder","canonicalTransport":"cloud",
 "assertedProjectApi":"cloud","assertedBranch":"main","expectationDigest":"<64 hex>",
 "verifiedCommit":"<40 or 64 hex>","verifiedTree":"<40 or 64 hex>","verifiedAtUnix":1700000000}
```

`assertedProjectApi` and `assertedBranch` are `null` when the caller omitted them; server-written evidence uses `null` for absence even though request bodies reject `null`, so the assertion stays recoverable. `receiptRef` is `hex(SHA256(json(["training-copy-receipt/1", spaceID, commandID])))`, at most 256 opaque bytes, not a storage path and not a capability. `canonicalTransport` is `cloud` for every verified P1 GitHub source; `assertedProjectApi` records which presence claim the caller made, so two otherwise identical creations remain distinguishable in provenance without forking the origin identity.

Replay and conflict rules: same `operationID` and same expectation replays; adding the expectation, removing it, or changing any presence bit or value under an existing `operationID` is `conflict`. A version-2 receipt is never upgraded; it remains immutable and replayable, and it is not training-copy eligible. Missing evidence is never guessed.

**Rationale and reuse evidence.** `GitHubProjectCloneSource` (`models4datatug/shared_project.go:98`) has no `projectApi` and no presence evidence, so the server cannot reconstruct a transport selection from old bytes. `ProjectBrief` already carries `projectApi` and `branch` (`models4datatug/project.go:113`), and `EnvironmentScope` already uses pointer fields to preserve presence and digests them as a canonical array (`datatug-core@30d63d2` `pkg/dto/environment_state.go:6`, `facade4datatug/environment_state.go:44`). The version-3 scheme reuses both precedents instead of inventing a repository-ID string encoding. A separate receipt adjunct (rather than mutating `GitHubCreateSource`) keeps every existing version-2 field and digest byte-identical.

**Failure behaviour.** A forged repository, folder, branch, transport or Space claim is `unsupported_source` or `conflict` and writes no receipt, no locator, no admission and no quota. A version-2 caller continues to create and replay exactly as before, but obtains no training-copy provenance.

**External finding (reported, not silently fixed).** At this revision the request validator does not cross-check `source.*` against `github.*` (`api4datatug/http_github_project_create.go:197`). An expectation-bearing request must enforce the cross-check; the pre-existing gap for requests *without* the expectation is outside this feature's authority and is reported to the parent rather than changed here.

#### REQ: canonical-identity

**Decision.** `TrainingCopyProjectRef` is a five-field object:

```json
{"storeId":"github.com","projectId":"repo@org@folder","projectApi":"cloud","branch":"main"}
{"storeId":"github.com","projectId":"repo@org@folder","spaceID":"space1","projectApi":"cloud","branch":"main"}
```

The first is a declaring reference (no `spaceID`); the second is a Space-owned destination reference.

Fields: `storeId` (1..64; exactly `github.com` in P1), `projectId` (the canonical GitHub form below), optional `spaceID`, optional `projectApi`, optional `branch`. Absent optional fields are omitted; `null` is rejected.

Canonical GitHub `projectId` is exactly the existing native form `NewGithubProjectID(org, repo, folder) = repo + "@" + org + "@" + folder` (`models4datatug/project.go:137`), parsed as three nonempty `@`-separated segments (`api4datatug/http_github_project_branches.go:105`), each segment validated by the existing GitHub owner/repository patterns and `template4datatug.ValidateFolder` (`models4datatug/github_project.go:21`). Total length is at most 512 UTF-8 bytes.

Origin identity is immutable: `originKey = hex(SHA256(json(["training-copy-origin/1", "github.com", repositoryID, folder, canonicalTransport])))`. It does not contain the mutable `owner/name` strings. The canonical `projectId` is derived from the provider-resolved current `owner/name` at the moment of verification and is recorded in provenance; it is a selector and display value, not the identity.

Alias and rename rule: this revision has no alias map and the provider does not follow renames. `ResolveRepositoryByName` rejects a response whose owner/name do not equal the requested ones (`githubauth4datatug/provider.go:522`, `:539`), and `repositoryMatches` requires ID, owner and name (`:802`). Therefore a rename makes an old `owner/name` selector unresolvable: a listing or admission naming the old pair returns `unauthorized`/`repository_denied`, never an empty result and never another origin's copies. A client that has refreshed to the new names resolves the same immutable `repositoryID` and reaches the same origin.

Space/local refusal: a declaring ref with `spaceID` present is not reinterpreted as a GitHub project; it is `unsupported_store` (list/open) or `unsupported_source` (create). For `github.com`, `spaceID` is absent on a declaring ref and required on a Space-owned destination ref. Any other `storeId` is `unsupported_store`; no Space/local store is reinterpreted as a GitHub store in P1.

**Rationale and reuse evidence.** Core's `ProjectRef` is `{storage, project}` only (`datatug-core@7dc8202` `pkg/dto/project_ref.go:6`) and cannot carry the transport presence or Space qualifier. The existing backend `SharedProjectRef` is `{storeId, spaceID, projectId}` (`models4datatug/shared_project.go:20`) and cannot carry `projectApi`/`branch` presence. The five-field shape matches what the client actually addresses today: the project brief key is `repo@org@folder`, and the brief carries `projectApi` and `branch` (`models4datatug/project.go:113`), written by `writeProjectBrief` from `facade4datatug/github_project_create.go:547`.

**Failure behaviour.** Conflicting embedded/explicit refs, a mismatched normalised folder, a `projectId` whose parsed owner/name do not resolve to the pinned `repositoryID`, or a Space/local selection all refuse without writing provenance. A repository rename produces a refusal, never a silent empty listing.

### Authority

#### REQ: authority-seams

**Decision.** The contract names the existing seams it reuses and adds only the two seams that genuinely do not exist. Source read authority and destination paid write authority are independent; neither substitutes for the other.

- **Source identity** — `githubauth4datatug.Provider.ResolveRepositoryByName` `provider.go:522`; signature `(ctx, firebaseUID, owner, name) (GitHubRepository, error)`; requires the returned owner/name to equal the request, so it does not follow renames. Use: resolve the declaring repository under the actor.
- **Source credential** — `ProviderSet.ForUser` `provider.go:206`, `Provider.AuthorizeRepository` `:610`, `AuthorizeRepositoryWithScopes` `:617`; actor-bound per-request client, `RepositoryRead`/`RepositoryWrite`, installation and OAuth scopes checked. Use: prove current source read and current destination write.
- **Source pin** — `githubstore4datatug.OpenProjectSnapshotAtHead` `project_snapshot.go:64`; signature `(ctx, client, folder, branch, head) (*ProjectSnapshot, error)`; one immutable commit, one tree, at most 4096 entries. Use: verify the pinned commit/tree and the manifest.
- **Destination read/membership** — `SharedProjectService.ResolveGitHubProject` `github_project_access.go:66`; checks ready locator/project, current linked contact and admission provenance; reads survive an ended Pro term. Use: list eligibility.
- **Destination write/billing** — `SharedProjectService.AuthorizeGitHubProjectWrite` `github_project_access.go:34`; additionally requires a current configured paid service. Use: open admission and record-opened eligibility.
- **Destination membership detail** — `readCurrentGitHubProjectMember` `shared_project_ai_eligibility.go:150`; contact-linkage based, not creator-only, requires `AccessProtected` and empty `UserIDs`. Use: per-candidate reauthorization.
- **Destination provenance** — `verifyGitHubAdmissionSource` `shared_project_ai_eligibility.go:190`; compares receipt binding with the project binding and does not know version-3 expectations. Use: extend for the version-3 adjunct.
- **Setup readiness** — `GetGitHubProjectCreateStatus` `github_project_status.go:128`; `pending_merge` is never ready, and readiness requires exact setup bytes in the merged PR or a verified repair. Use: readiness derivation.
- **Setup capabilities** — `GitHubSetupPullRequestRepository` `github_project_create.go:44`, `GitHubSetupRepairRepository` `:51`; create/read/verify/repair, optional interfaces. Use: preserve exactly.
- **Identifiers** — `IDGenerator` `ports.go:16`; `NewID(ctx) (string, error)`, host supplied. Use: destination project ID only, never an open handle.

Two seams are new and must be added, not inferred:

1. **Verified expectation comparison** — a facade function that, given the authenticated actor, the pinned `source`, the explicit `github` binding and the expectation, resolves the repository, authorizes a read at the pinned commit, verifies the tree, computes the canonical `projectId`, compares the complete expected ref and returns sealed origin evidence or a typed refusal. It performs no writes and no destination billing check.
2. **Training-copy provenance read** — a facade function that, given a destination Space/project, returns the sealed version-3 adjunct plus the immutable receipt identity, or `unsupported_provenance`. It never defaults a missing adjunct.

**Rationale and reuse evidence.** `ResolveGitHubProject` deliberately outlives a Pro term while `AuthorizeGitHubProjectWrite` requires a current paid service; conflating them would either hide a copy from a legitimate reader or let a lapsed payer train. The pending-setups and capabilities routes are explicitly not admission or issuance: the former is actor-filtered recovery metadata (`github_project_status.go:59`), the latter a per-project probe that sets `QuerySave` by probing authority (`http_github_project_capabilities.go:57`).

**Failure behaviour.** Every seam fails closed with the existing taxonomy (`ErrSharedProjectUnauthorized`, `ErrGitHubProjectNotRegistered`, `ErrGitHubRepositoryDenied`, `ErrCredentialMissing`, `ErrReauthorizationRequired`, `ErrGitHubOutcomeUncertain`). A missing provider or service port is 503, exactly as the existing handlers do at `api4datatug/http_github_project_create.go:207`.

### Storage and Discovery

#### REQ: storage-placement

**Decision.** All new state is server-only, under one approved root, with no new root and no browser read or write.

- `ext/datatug/trainingCopyPartitions/github-v1` — partition: global limits, generation, epoch, cutoff, cursor key.
- `ext/datatug/trainingCopyPartitions/github-v1/actors/{actorHash}` — actor: per-actor sequence, issued ordinal, live counts, byte count.
- `.../actors/{actorHash}/destinations/{destinationKey}` — actor destination: latest opened sequence and handle for this actor and destination.
- `.../origins/{originKey}` — origin: immutable origin identity (repositoryID, folder, canonical transport).
- `.../origins/{originKey}/destinations/{destinationKey}` — origin destination: candidate pointer (Space, project, receipt ref, canonical destination, listed flag, revision).
- `.../snapshots/{snapshotID}` — snapshot manifest: frozen reservation, ordering, high-water emitted state, cursor key epoch.
- `.../snapshots/{snapshotID}/chunks/{index}` — snapshot chunk: bounded candidate references, at most 256 KiB each.
- `.../openOperations/{tokenHash}` — open operation: issued handle payload binding, state, sequence.

Key factories to add in `models4datatug`: `NewTrainingCopyPartitionRecord`, `NewTrainingCopyActorRecord`, `NewTrainingCopyActorDestinationRecord`, `NewTrainingCopyOriginRecord`, `NewTrainingCopyOriginDestinationRecord`, `NewTrainingCopySnapshotRecord`, `NewTrainingCopySnapshotChunkRecord`, `NewTrainingCopyOpenOperationRecord`, plus hashes `TrainingCopyActorHash`, `TrainingCopyOriginKey`, `TrainingCopyDestinationKey`, `TrainingCopyTokenHash`, `TrainingCopyReceiptRef`. The partition factory resolves `ext/datatug` through `models4datatug.GlobalExtensionKey()` once the root-cutover lands, and uses no second global key definition.

Hashes: `actorHash = hex(SHA256(json(["training-copy-actor/1", actorID])))`; `destinationKey = hex(SHA256(json(["training-copy-destination/1", spaceID, sharedProjectID])))`; `tokenHash = hex(SHA256(json(["training-copy-open/1", openOperationId])))`. Storage documents may hold the raw actor ID for audit, exactly as `SharedProjectCreateReceipt.ActorID` does today; keys remain hashed so the index cannot be enumerated by guessing a UID.

Writes are added only inside existing transactions that already own the relevant authority: the origin and origin-destination documents are inserted in `reserveGitHubCreate` (`facade4datatug/github_project_create.go:290`) together with the project, receipt, locator, operation, admission and contact writes; readiness transitions bump the origin-destination revision in `finishGitHubCreate` (`:495`); closure marks the pointer unlisted and removes the opened receipts in `markGitHubCreateClosed` (`github_project_status.go:264`). No second clone operation and no unbound side write is introduced.

Deletion and lifetime policy:

- Destination project closed or deleted: pointer becomes `listed:false`, actor destination and opened receipts for that destination are deleted, actor counters decremented; the immutable `projectCreates` receipt and its provenance remain (native retained evidence), and the origin document is deleted only when its last pointer is gone.
- Membership revoked: no index write. Listing and admission re-read membership, so the copy simply stops being emitted for that actor; other members are unaffected.
- Space archived or deleted: the native Space lifecycle revokes membership, so candidates are hidden without an index write; the destination project record disappears through the same native path, and the pointer becomes unlisted and its receipts are reclaimed through the closure/repair transaction rather than a second deletion mechanism.
- Actor: the actor document is deleted only when `liveReceipts`, `liveIssued` and `liveSnapshots` are all zero. Because `openedSequence` is observable only through a listed copy, deleting the counter when no copy remains cannot be observed.
- Snapshots: reclaimed at 15 minutes, or earlier on cancel/error; chunks are deleted with the manifest in bounded batches.
- Issued opens: reclaimed at 24 hours plus one hour of grace. An opened receipt is retained while its destination exists.
- Origin evidence: retained while any destination pointer exists.

**Rationale and reuse evidence.** `spaces/{space}/ext/datatug` is the existing Space extension key (`models4datatug/shared_project.go:52`); receipts already live at `projectCreates/{sha256(commandID)}` (`:174`) and admissions at `projectAdmissions/{projectID}` (`models4datatug/shared_project_admission.go:113`). The global extension is required because a per-Space counter cannot order one actor's opens across Spaces. The alternative — keeping the counter in the actor's user record — was rejected because `users/{uid}/ext/datatug` is a user-owned index that clients already read and rewrite (`models4datatug/project.go:122`), and the contract forbids browser-visible ordering state. The alternative of a new root collection was rejected because the root policy explicitly lists `ext` as approved and the two DataTug GitHub roots as legacy.

**Failure behaviour.** A missing partition document is initialised once in a transaction with the configured epoch floor; a partition whose `issuerEpoch` is below the deployment floor refuses issuance (`restart_required`). No browser write path exists; Firestore rules must deny client access to the whole subtree before activation, exactly as the existing server-only roots require (`models4datatug/shared_project_admission.go:11`).

#### REQ: candidate-discovery

**Decision.** Candidate discovery is an index query, not a project scan, and never a `GetAll`.

- At creation, one origin-destination pointer is written for the verified origin, regardless of who created it. This is why listing is not creator-only: any member's copy is indexed.
- Listing for one declaring project reads exactly one origin and pages its `destinations` collection ordered by document ID, 100 per read, starting after the last key.
- Eligibility is never inferred from the index. Each candidate is reauthorized with the existing destination read seam before emission; the index supplies candidate references only.
- Discovery stops at 1000 candidate identities or 1 MiB of canonical candidate state, whichever comes first. Exceeding either bound is `listing_limit` with no partial "complete" claim. There is no hidden first-20 or first-50 truncation and no `truncated` boolean that pretends to be complete.
- Legacy candidates are excluded, not guessed: a copy created before this feature, or created with a version-2 receipt, has no pointer and is not discoverable. It is never reconstructed from a title, template ID, pending setup or browser claim.

**Rationale and reuse evidence.** The only exhaustive-looking existing query is the pending-setup query, which is capped and actor-filtered (`facade4datatug/github_project_status.go:27`, `:69`). The repository's query convention already uses document-ID ordering and an explicit `Limit` (`:69`), and DAL supports `DocumentID()` ordering; this contract keeps that convention. A scan over all Space projects would be unbounded and would also read projects the actor cannot see.

**Failure behaviour.** A read error during discovery is `transient` (503) and releases the reservation. A candidate pointer whose destination no longer validates is marked unlisted in the same repair transaction that observed it, then withheld for that page. An origin with no pointer yields `empty`, not an error, for an actor who can read the declaring project.

#### REQ: snapshot-budgets

**Decision.** Listing pages are served from a durable, bounded snapshot so that a multi-page enumeration is consistent and cannot be turned into an unbounded materialisation.

Reservation happens **before** assembly, in one transaction over the partition and actor documents:

- Per actor: at most 4 live snapshots, 4 MiB reserved.
- Per partition: at most 128 live snapshots, 128 MiB reserved.
- Each reservation books exactly 1 MiB before assembly: the worst-case canonical snapshot state. The in-memory assembly copy is the same content and is bounded by the same 1 MiB; it is not an extra allocation, but no snapshot may start unless its full 1 MiB is already booked, so two instances can never materialise more than the partition has reserved. Byte counts mean UTF-8 byte length of the canonical state, not rune count.
- Exceeding a limit is `listing_limit`; a reservation is never silently shrunk.

Assembly then streams candidates into a frozen, sealed state:

- Candidate references are written as chunks of at most 256 KiB; the manifest is at most 64 KiB; the assembled canonical state is at most 1 MiB; there are at most 8 chunks.
- The frozen order is `openedSequence descending, destinationKey ascending`; a copy this actor has never opened has sequence 0 and sorts last, tie-broken by key. The order is fixed at seal and is not re-sorted while the snapshot is served.
- Sealing is a second transaction that verifies the counted bytes and chunk count against the reservation, sets `state:"sealed"`, `candidateCount`, `chunkCount`, `bytes` and `expiresAt = now + 15 minutes`, and releases the unused part of the 1 MiB reservation.
- Publication happens only after that transactional verification. There is no in-memory counter, no per-process partition and no application cache that can drift from the durable values.

Cursor: at most 1024 bytes, encoding `version, snapshotID, nextIndex, issuedAtUnix` and an HMAC-SHA256 tag over those fields plus `actorHash`, `originKey` and the snapshot `generation`. The key lives in the partition document, is generated once from `crypto/rand`, is never accepted from a request, and is rotated only when the epoch advances. A cursor whose tag fails, whose snapshot is gone, whose generation differs, whose actor/origin differs, whose key epoch is retired, or which is older than 15 minutes is `restart_required`/`unauthorized` and never a fresh first page.

Page size is fixed at 50 items; the client cannot raise it. A previous cursor may be replayed: the same range is re-served (items reauthorized, so they may differ) and the same next cursor is returned, while the manifest high-water `(nextIndex, emittedCount)` advances monotonically only. This makes a lost page response safe without ever repeating an item in a way that changes the envelope.

Crash, cancel and reclamation:

- A `building` manifest older than 5 minutes is marked `unservable` transactionally, then its chunks are deleted and its bytes released.
- Cancellation and error take the same path.
- Reclamation is idempotent: the state transition `building|sealed → unservable` and the byte release happen in one transaction that checks the manifest was not already released, so a retried reclaimer cannot double-release.
- A unique, never-reused `generation` makes every cursor of a reclaimed snapshot permanently invalid.

**Rationale and reuse evidence.** Firestore's per-document limit is why the existing setup proof is bounded below 1 MiB by construction (`facade4datatug/github_project_clone.go:13` comment, constants `:16`). The same reasoning bounds the manifest and chunks here. `cloud.google.com/go/firestore@v1.26.0/transaction.go:59` shows the SDK default of 5 transaction attempts; therefore the actor-counter retry budget is specified explicitly below rather than assumed. The existing environment-state code already derives a scope binding by hashing a canonical array that includes optional pointers (`facade4datatug/environment_state.go:44`), which is the same technique used for cursor binding.

**Failure behaviour.** A reservation that cannot be sealed is released, never served. A page that hits a provider failure is `transient` and does not advance the high-water mark. A snapshot whose chunks fail an integrity check is `restart_required`. There is no fallback that serves an unbounded or partially written snapshot.

#### REQ: issuance-time

**Decision.** One concrete handle scheme, one durable clock rule, one epoch rule.

- Handle: 32 bytes from `crypto/rand`, unpadded base64url, 43 characters. It is a bearer capability, not a signed token; the durable record is the authority. There is no signing key to own, rotate or leak, which removes an entire failure class. Rejected alternative: an HMAC-signed payload token. It would exceed the 128-character bound once actor, destination, origin and expiry are bound, and it would still require the durable record for replay and sequence, so it adds key custody without removing a read.
- Record: `openOperations/{tokenHash}` holds `actorID`, `actorHash`, `originKey`, `destinationKey`, sealed origin and destination refs, payload digest, `epoch`, `ordinal`, `issuedAt`, `expiresAt`, `state` and (once opened) `sequence`. The raw handle is never stored.
- Nonce and ordinal: the 32 random bytes are the nonce; `ordinal` is the actor's monotonic `issuedOrdinal`, incremented in the same transaction as the insert. `(actorHash, epoch, ordinal)` is unique by construction; handle uniqueness is stronger and independent of the ordinal.
- Payload binding: `payloadDigest = hex(SHA256(json(["training-copy-open-payload/1", destinationCanonical, originCanonical, expectedProofRefOrNull])))`. A different payload under the same handle is a conflict; it can never be "reissued".
- Expiry: hard 24 hours from `issuedAt`, evaluated against the durable acceptance cutoff, never against a client value and never against a process-local clock alone.
- Cutoff: the partition stores `acceptanceCutoff`. Every validating transaction computes `effectiveNow = max(now, acceptanceCutoff)`; if `now + 5 minutes < acceptanceCutoff` the request fails closed with `restart_required` and the cutoff is not lowered; otherwise the transaction stores `max(acceptanceCutoff, now)`. A restart, rollback or restored older backup therefore cannot extend a token's life.
- Epoch: the partition stores `issuerEpoch` and `minimumAcceptedEpoch`. A token is acceptable only when its epoch is at least `minimumAcceptedEpoch`. Advancing `minimumAcceptedEpoch` retires an epoch irrevocably; an older epoch row may then be deleted, and any surviving token of that epoch is rejected by comparison, not by a per-token tombstone. The deployment supplies a minimum epoch floor in host configuration; a partition whose `issuerEpoch` is below that floor refuses issuance (`restart_required`) until an operator advances it, which is the backup-recovery guard.
- Reclamation: issued-unopened records are deleted after 24 hours plus one hour of grace; opened receipts are retained while the destination exists. Reclaiming an issued record cannot revive it as a fresh issuance because a new handle is fresh randomness and an absent record is `invalid_operation`, never `admitted`.

Per-actor mutation and concurrency:

- `record_opened` writes, in one transaction: the open record (`issued → opened`, `sequence`), the actor counter (`sequence`, `liveReceipts`), the actor-destination edge (`latestSequence`, `latestTokenHash` when greater), and the partition cutoff. That is four document writes on top of the authorization reads already described; the write set is explicitly bounded and no provider I/O occurs inside the retrying transaction.
- The actor counter document is the single serialization point for one actor's order. The SDK default is five transaction attempts (`cloud.google.com/go/firestore@v1.26.0/transaction.go:59`), which is not enough for 100 concurrent writers, so the DAL seam retries `Aborted` with jittered backoff for a bounded budget of 10 attempts; after that it returns `transient`. The same handle retried later still returns its original sequence if it committed, or allocates exactly one new sequence if it did not.
- Exhaustion: when `sequence` would exceed `9007199254740991`, refuse with `exhausted`, write nothing and never wrap.
- Live issued budget: at most 256 issued-unopened handles per actor; beyond that, `open_limit`. Expiry and reclamation reduce the count.

**Rationale and reuse evidence.** `githubauth4datatug/provider.go:819` already generates URL-safe random tokens with `crypto/rand` for OAuth refresh attempts, so the primitive and its test seam exist. The `Watch` authority code already uses a durable `Revision` with explicit revoke/revive and overflow refusal (`facade4datatug/watch_authority_enrollment_test.go`, `TestWatchAuthorityCapacityRevisionCannotOverflow`), which is the same shape of bounded durable counter used here. `SharedProjectService` already receives a trusted `now func() time.Time` (`shared_project_create.go:72`), so no new clock abstraction is needed.

**Failure behaviour.** Unknown, foreign, expired, retired-epoch or rolled-back-clock requests fail closed with no sequence and no projection. A duplicate handle with a changed payload conflicts. A crash before commit allocates nothing; a crash after commit is repaired by the receipt on retry. No path treats an unknown handle as fresh issuance.

### Copy Rules and Phases

#### REQ: copy-rules

**Decision.** The destination copy keeps the existing declarative-only allowlist and adds exactly one exclusion, with everything else unchanged.

- `walkthroughs/` as a path root is excluded from the destination copy **before** ordinary content iteration on the GitHub source path. A source that contains a `walkthroughs/` root must copy successfully with the rest of its declarative content, rather than failing on the first unallowed file. The demo path is a generated archive, so the same rule is enforced at template generation: the generation gate refuses a template archive containing a `walkthroughs/` root, and the two paths cannot drift. The pinned demo template inspected here contains no such root; it contains `scenarios/chinook-customer-coverage-walkthrough.json`, which stays because `scenarios/` is an allowed declarative root.
- The ordinary allowlist roots, safe extensions, metadata exceptions, secret scans, YAML/JSON validation and `32`-file / `600 KiB` clone / `850 KiB` proof / `900 KiB` operation bounds are unchanged (`githubstore4datatug/project_clone.go:19`, `:34`, `:49`; `facade4datatug/github_project_clone.go:15`).
- Target IDs are preserved: copied query, board, check and scenario identifiers are not rewritten. The manifest's `id`, `title`, `access` and `created` are regenerated exactly as today (`facade4datatug/github_project_clone.go:30`), and the runtime declaration remains pinned to the original source commit/tree sealed in the receipt.
- Credentials, workflows and executables remain refused: `datatug-project.json` must exist and be valid, and any unallowed file, literal credential, secret-like key or executable extension still fails the copy.
- `.db` fixtures are **not admitted** in P1. A source containing `fixtures/**/*.db` keeps its current outcome (refused as `invalid`). The existing `.sqlite` allowance under `fixtures/` is a pre-existing opaque-binary exception and is preserved byte-for-byte; widening the opaque-binary surface to a second extension without content inspection would relax the credential rule, and there is no native consumer or template evidence for `.db`. The only admissible future form is a reviewed bounded admission in P3 with an explicit size ceiling, no execution and an owner-declared fixture manifest; that form does not exist today.

**Rationale and reuse evidence.** The allowlist currently fails closed on the first unallowed name (`githubstore4datatug/project_clone.go:54`), so a `walkthroughs/` root is a hard failure rather than an exclusion. Excluding it is the smallest change that keeps the safety boundary intact. The demo archive is a separate, generated path with an exact file-count check (`template4datatug/demo_project.go:131`), which is why the template gate — not the runtime allowlist — is the correct place to prevent drift. The inspected demo manifest uses `.sqlite` for fixtures, which is the evidence that `.sqlite` is the established form and `.db` is not.

**Failure behaviour.** A refused file still refuses the whole copy; there is no partial destination. A `walkthroughs/` root never refuses the copy and never reaches the destination. A `.db` file refuses the copy with the existing `invalid` taxonomy.

#### REQ: phase-allocation

**Decision.** P2–P6 remain mandatory and explicitly unavailable.

- P1 delivers no Apps client, no switcher UI, no prefetch suppression proof and no browser lifecycle proof. The server contract is safe under prefetch (issuance allocates no order), but the claim "hover does not count as an opening" is only proven by P2's genuine-navigation lifecycle.
- Space (P4) and local (P5) copies require their own storage and identity contract. This artifact's `spaceID`-present refusal is a P1 constraint, not a product decision that Space copies are unsupported.
- P3 owns safe larger copies and any additional source shape, including the `.db` bounded admission above.
- P6 owns integrated browser/provider acceptance. No phase in this artifact adds cohort, result, export or email functionality.
- No final Feature status or completion claim may rest on P1 alone.

**Rationale and reuse evidence.** The proposal and its independent review both state that removing Space/local or P2–P6 scope would shrink approved product scope. The backend already distinguishes read from paid write (`github_project_access.go:66` vs `:34`), which is the boundary P2 must prove on the client.

**Failure behaviour.** A client that calls a P1 route from a Space/local journey receives the explicit P1 refusal (`unsupported_store`/`unsupported_source`), never a silent reinterpretation as a GitHub copy.

## Acceptance Criteria

Acceptance criteria are future implementation acceptance targets. They are not evidence that any of this exists today. Each names the observable HTTP/storage outcome.

### AC: list-enumeration

Scenario: exhaustive bounded pagination
Given an actor who can read a declaring GitHub project with eligible same-origin copies
When the actor pages through `list` with the returned cursors
Then every copy that was eligible at snapshot seal and is still eligible when served appears exactly once, `nextCursor` is present on every non-exhausted page and absent on the exhausted page, a page whose scanned candidates were all withheld is `ok` with an empty `items` and a cursor, a final zero-item page after earlier results is `ok`, and an origin that never emitted an eligible item is `empty` without a cursor.

### AC: list-refusal-nondisclosure

Scenario: foreign actor and unsupported provenance
Given an actor who cannot read the declaring project
When that actor calls `list` for an origin that exists and for one that does not
Then both receive the same 403 `unauthorized` envelope with no items, cursor, count, identifier or completeness field, and `unsupported_provenance` is reachable only after the declaring-project read check succeeds.

### AC: open-issuance-no-order

Scenario: lost admission response
Given a ready eligible destination
When admission succeeds and its response is lost, the client calls admission again, and the first handle is never used
Then no sequence is allocated by either admission, the listing `openedSequence` for that destination is unchanged, the abandoned handle expires, and a genuine later entry obtains a different handle and the next sequence.

### AC: record-order-idempotency

Scenario: retry, conflict and concurrency
Given one actor with a valid issued handle
When the same handle and payload are recorded twice, a different payload is sent under that handle, and 100 distinct valid handles are recorded concurrently with bounded retries
Then the first payload keeps its original sequence, the changed payload returns `operation_conflict` with no sequence, and every committed open has a unique strictly increasing sequence with no duplicate or regression.

### AC: token-expiry-epoch

Scenario: expiry, rollback and retirement
Given an issued handle
When the durable cutoff advances past 24 hours, the process clock is rolled back, the epoch is retired, or a restored partition reports an epoch below the configured floor
Then the handle is refused as `operation_expired` or `restart_required` with no sequence, no projection and no lowering of the stored cutoff, and an unknown handle is `invalid_operation`, never a fresh issuance.

### AC: create-expectation-compat

Scenario: version-2 and version-3 creation
Given the existing version-2 create request bytes and a receipt created before this feature
When the same bytes are replayed without the expectation, and the same source is created twice with an absent versus `cloud` `projectApi`
Then version-2 digest, replay and receipt bytes are unchanged, the two expectation-bearing creations produce distinct version-3 digests and provenance while sharing one canonical origin, and adding, removing or changing the expectation under an existing `operationID` returns `conflict`.

### AC: identity-rename-alias

Scenario: canonical identity and rename
Given a pinned source with a canonical `repo@org@folder`
When a request names a different repository, folder, branch, Space or transport, or the repository has been renamed and the client still sends the old owner/name
Then the request is refused without writing provenance, and a client refreshed to the current names reaches the same immutable origin rather than a second origin.

### AC: snapshot-budget-reclaim

Scenario: reservation, limits and reclamation
Given an actor and a partition with live snapshots
When the fifth snapshot is requested, discovery exceeds 1000 candidates, assembly crashes mid-write, or a reclaimer retries after a partial release
Then the request is `listing_limit` or `transient` as specified, the reservation is released exactly once, no partial snapshot is served, and every cursor of the reclaimed generation is permanently `restart_required`.

### AC: storage-authority

Scenario: fresh authorization over the index
Given an indexed candidate whose creator or membership has changed
When a different current member lists it, a revoked member lists it, and the destination is later closed
Then the current member sees it, the revoked member does not, the closed destination stops being listed, and no browser read or write to the partition is possible.

### AC: copy-allowlist

Scenario: walkthrough root and fixture compatibility
Given a source project containing a `walkthroughs/` root, an allowed declarative tree and a `fixtures/` directory
When the copy is created
Then the copy succeeds without the `walkthroughs/` subtree, preserves target IDs and the existing 32-file/600 KiB/850 KiB/900 KiB bounds, keeps `.sqlite` fixtures, still refuses `.db` fixtures, credentials, workflows and executables, and a demo template containing a `walkthroughs/` root is refused at generation rather than at copy time.

### AC: authority-split

Scenario: read versus paid write
Given a copy owned by a Space whose payer's Pro term has ended, and a member with current read authority but no current write authority
When that member lists and then admits an open
Then listing succeeds and shows the copy, and admission is refused `unauthorized`, proving source read, destination read and paid destination write are independent.

### AC: phased-scope

Scenario: retained phases
Given this P1 implementation
When a Space-source, local-source, Apps-switcher or hover-only journey is attempted
Then it receives the explicit P1 refusal or remains unavailable, and no result claims P2–P6, no cohort/result/export/email capability and no GitHub-only final completion.

### AC: decoding-strictness

Scenario: duplicate, null and unknown adversaries
Given a valid request body
When the body adds an unknown field, an explicit `null` optional field, a case-variant duplicate name, a non-UTF-8 byte, or a body over 7 KiB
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

## Open Questions

None within this feature's authority. Two external items are recorded for the parent and are not design questions awaiting selection: (1) the Backstage owner pin `0950eed8639f88066b742f58b281da01817cfff4` is not fetchable and no replacement was provided; (2) the request validator's missing `source.*`/`github.*` cross-check for requests without the new expectation is pre-existing and outside this feature's authorized change surface. Both are reported in the handoff rather than silently resolved here.

---
*This document follows the https://specscore.md/feature-specification*
