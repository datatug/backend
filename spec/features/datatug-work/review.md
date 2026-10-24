# Independent architecture review

Reviewer: independent `architecture_review` agent, 2026-10-23, draft commit `ec5a099`.
Verdict: changes required; no unavoidable implementation blocker. No code or browser tests were claimed.

| Finding | Severity | Resolution for version 2 |
|---|---|---|
| R1 Shared session authority, index ownership and native recovery undefined | Critical | Immutable WorkItem association; stable context index owner; explicit transaction-bound Work entry points. Ordinary session routes remain private. Execute through an actor-owned private snapshot and existing Detective pin/settlement path, with source provenance and Case evidence handoff. |
| R2 Context and Work atomic boundary undefined | Critical | Caller-owned DALGO transaction; buffered session writer counterpart to ReaderInTransaction; read all membership/item/context heads before flush. Same transaction commits item/context/receipt/activity. |
| R3 Proposed lifecycle differs from legacy | High | Treat reopening as intentional versioned behavior; preserve old event folding and historical resolution. See version-2 lifecycle decisions. |
| R4 Project owner vs accountable owner unclear | High | Explicit role/action matrix and creation defaults below; accountable ownership grants no project administration. |
| R5 Migration cutover insufficient | High | Migration gate per project; deterministic namespaced identity, source versions/checksum manifest; legacy shared mutations reject until migrated then delegate. Multi-project incidents require explicit placement and are not silently duplicated. |
| R6 Artefact scope and graph races omitted | High | Structured existing artefact refs plus project graph version fence; normalized relationship ID. |
| R7 Snapshot retention after revocation unspecified | High | Snapshot becomes independently retained child data only within the same project and environment policy. Every read checks current child scope access; source loss blocks refresh/acceptance. Proposals store immutable references only. |
| R8 API/storage/My Work detail insufficient | Medium | Typed request/response contract, hosted profile and explicit discovery coverage specified below. |

## Version 2 implementation decisions

### Context transaction and execution boundary

Add immutable optional `Session.WorkItemID`. Empty retains all private behavior. Nonempty is created exclusively through trusted Work code and is hidden from private ListSessions. Ordinary Session API may not read, mutate, pin or delete a Work session. Work routes supply a policy bound to the current item, exact session ID/database/project and current DALGO transaction. The principal remains the authenticated human; the session's creator/index owner remains stable across collaborators. All context record writes use that stable index owner, while audit/receipts retain the real actor. Authorized revision listing uses the session index owner and still filters the exact session/bag.

Add a buffered transaction adapter to `sessioncontext.DALRepository`: it uses the caller's DALGO read/write transaction, exposes existing Repository behavior, and flushes only after every Work/context/authorization read is complete. No nested transactions. Private Execute retains its current transaction lifecycle. Work creation establishes item/session reciprocity in one commit. Delegation, context refresh and proposal acceptance likewise commit their affected items, bag heads, receipts and activities together.

Shared Work sessions support bag creation/rename/entry/apply/clear; Work lifecycle governs mutation. They do not directly run queries/Checks. “Run using this context snapshot” copies selected immutable entries into a fresh investigator-owned private session in the same transaction. Existing native input pinning, recovery, redaction and evidence delivery then operate unchanged, linked to the same Case. Reassignment does not change an accepted run's actor or private input ownership. Work access revocation blocks new snapshots; private outcome settlement may complete under the existing trusted recovery contract without disclosing the result to the revoked Work reader.

Inheritance copies named bags/typed revisions using existing contracts. Provenance records source session, bag, entry and revision IDs, without duplicating values in Work records. Follow-parent is a recorded policy with explicit refresh; edits are local. Local overrides are never replaced by refresh. A conflicting refresh produces a review result with no writes. Proposal records contain source/destination item/session versions and selected immutable EntryRefs, never values. Acceptance checks current membership, scope and both heads before copying. Snapshot copies are independently retained same-project child data; access still requires current child environment/identity-domain policy. Source deletion/revocation blocks refresh and proposal acceptance, but does not promise remote erasure of already-authorized snapshots. No cross-project snapshot copy.

### Roles and defaults

| Action | Project viewer | Project contributor | Project owner/assignment manager |
|---|---|---|---|
| Read metadata/context | Current project grant; context also needs source scope | Same | Same |
| Create | No | Yes; self accountable owner and self primary assignee by default | Yes; may choose admitted members |
| Edit description/priority/due, add evidence/comment, transition Case/Task | No | Only when item owner or assigned; may create and own a child remediation Task | Yes |
| Change accountable owner/assign others | No | No; self assignment only at creation | Yes |
| Resolve/close/reopen Incident | No | Only if accountable owner | Yes |
| Propose context to parent | No | Authorized child participant with parent read access | Yes |
| Accept proposal | No | Parent accountable owner with parent write/scope access | Yes |
| Modify project membership/source permissions | Existing project administration only | Existing project administration only | Existing project administration only |

All target members are validated through current reciprocal project-contact linkage independently of the caller's permissions. Item creator has no permanent privilege. Existing saved project bookmarks are discovery hints only. My Work explicitly reports its admitted project set and partial failures; it must use the existing identity-linked project inventory where available and must not claim complete organization-wide coverage from bookmarks.

### Lifecycle details

Common categories: Incident open=open; investigating/mitigating/recovering/watching=active; resolved/closed=done. Case active=active, closed=done, archived=archived. Task open=open; in-progress/blocked=active; done/cancelled=done. Reopening clears current closure metadata, records reason/actor and preserves historical closure events. Incident reopen invalidates the current resolution pointer while retaining the immutable criterion and prior proof as history; new resolution requires proof against the current criterion/version. Watching and closed require explicit outcome metadata. New Work reopen/archive transitions are deliberate pre-launch changes; old Fold continues validating old streams and cannot be used as a second current status authority.

### Migration and relationships

Use canonical IDs deterministic namespaced hashes of legacy kind, project, and source identifier (see `workLegacyID`); new items use server-generated IDs. Per-project migration control stores schema version, state, source digest, cursor and source→destination map. Exclusive migration state fences legacy shared-field mutations. Dry run flags a legacy Incident with zero/multiple project references for explicit placement before cutover; it never duplicates one identity into two authorities. Batch migration reads expected source versions, preserves full original records/history, writes Work records/type extension references and migration receipts atomically, and advances cursor only on commit. Cutover requires counts/checksums and no pending source. Legacy HTTP adapters continue emitting their established shapes using Work-derived metadata and route writes to the Work authority, checking canonical version plus legacy evidence sequence where relevant.

Relationship targets reuse structured artefact identity: kind, store/project, folder, resource ID and environment as applicable; Work targets use project-scoped item ID. Symmetric related/duplicates normalize lexicographic endpoints; parent/blocks/reference are directed. Edge IDs hash normalized scope/type/endpoints. Every graph mutation checks/updates one project graph revision, serializing cycle checks and uniqueness with competing graph writes. No hard delete; archival leaves edges intact. Missing/revoked artefact references show unavailable without hidden titles/values.

### First supported profile and API limits

Collaborative Work first uses existing hosted Firestore operational storage. Registered Git projects may use that same operational backend only through their existing verified registration; unregistered Git and local single-user CLI projects advertise Work unavailable until identity and operational mounting are wired. This is an explicit capability boundary, not a claim of local multi-user support. Existing private local sessions continue using their proven SQLite mount. No new storage engine.

Title 1–256 UTF-8 characters; description/closure criteria 16 KiB; comment/closure summary 4 KiB; 20 assignees; 100 records/page with default 50; bounded parent depth 32 and relationships per item 200. Text is plain, never HTML. Comments append only in this slice, with no silent editing. Item list sorts updatedAt descending with ID tie-breaker; cursor binds project, filters and last key. Filters are type, owner, assignee, status, priority, due category, relation and case-insensitive title/description search; invalid combinations are rejected. Capabilities include read/create/edit/assign/transition/context and supported storage/identity constraints. My Work paginates admitted projects and their item pages and shows partial results when an admission fails.

Keyboard behavior: every picker/drawer has a visible label and dismiss action, focus enters the opened overlay and returns to its invoking button, Escape dismisses, and no background control is interactive while modal. Mobile secondary filters use a labeled Ionic modal; active filters remain visible as removable chips. No eight-control toolbar at narrow width.

## Review status

Independent reviewer confirmed: **Version 2 architecture decisions approved for implementation. No remaining architectural blocker.** R8 typed contracts remain a required implementation checkpoint before parallel frontend/API coding. Verification must cover every ordinary session endpoint, atomic rollback, concurrent graph cycles, bounded migration records and stale resolution proof after reopen. Test names/results remain pending; this is a decision record, not a claim of completed functionality.
