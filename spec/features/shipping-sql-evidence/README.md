---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Hosted shipping SQL and pinned evidence

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/shipping-sql-evidence?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/shipping-sql-evidence?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/shipping-sql-evidence?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/shipping-sql-evidence?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Fixed-source authorized SQL execution and durable project-shared Incident evidence using immutable native shipping revisions.

## Problem

Shipping saved SQL, Check nodes and board references currently have no admitted executable source. Ephemeral creator-only snapshots cannot retain collaborative Incident evidence through edits, reset and restart.

## Behavior

All records remain descendants of the native Space/project. A fixed environment-bound shipping source publication is written through authenticated Go APIs with current native project write rights and immutable actor-bound receipts. Publication grants no new IAM principal and never overrides configured environment denial. A missing/revoked binding is unavailable, not a Demo fallback. Accepted pins require the original publication revision to remain current; re-enabling after revocation creates a new grant revision and does not automatically restore opens of evidence admitted under the former grant. Stored evidence is retained without weakening current rights.

One transaction-aware admission resolves SQL definitions using only connection `shipping-working-copy`. Acceptance captures immutable source generation/revision/database hash/configuration/fixture/schema and binding revision before execution. Whole Checks use one source pin; worker lease Generation is separate. Every current board read/list/save/replay and every execution/finalize/open rechecks current rights. Reads and capacity checks precede transaction writes.

Actual SQLite is materialized privately from accepted immutable bytes and removed after execution. Exactly one SELECT/read-only CTE is admitted by the pinned SQLite AST parser with fixed table/view/sequential CTE scopes (no self/forward references, including recursion without the optional RECURSIVE keyword), named typed binds and pure functions. Independent immutable/read-only/query_only connections, resource limits, five-second deadline, 1000 rows and 150 KiB result cap apply. Unsafe SQL, unknown AST kinds, coercive precision loss, paths, networks and table functions refuse execution.

An explicit Run and attach to Incident request authorizes project sharing of admitted executed inputs/held rows/provenance only. Server reconstructs Incident/Case/session/Bag/entry identities and an immutable applied manifest from the actual enabled AppliedContextSet slots and versions. Browser provenance cannot authorize a run. `appliedManifestRef` is a domain-separated canonical identity of the actual selected native AppliedSlot, DB/project/session, Bag ID/version/clear-version, scope/generation, Incident and selected typed inputs. Mutable Case version and whole Session/ContextSet bookkeeping are excluded from this identity. Explicit selected session/Bag/slot audit projection DTOs retain only exact admitted identity/owner/state/version/context-set/fence and selected revision facts; private title/default/unselected Bag IDs/pending activity and incidental timestamps are omitted. Full selected per-run audit facts remain retained under a separate verified `auditSHA256`; current capture equality/fence checks are unchanged. Case-attached red/correction/replay must preserve the selected identity while retaining different exact Case-version audit facts, so a fixed criterion never rebinds after red. For this bounded pinned shipping profile, every executed node order_id must equal the admitted selected native order_id; ordinary unlinked execution remains unchanged. Cold-open results expose exact retained node inputs separately from root selected inputs. Only completed Check executions may publish attached CheckRunRefs; completed failing validator outcomes remain openable. Partial/error execution publishes neither pinned availability nor an Incident attachment. Existing private working context remains private. Pinned execution admission retains exact accepted definitions and source/context facts; current contacts can reuse admitted evidence with original actor audit identity.

Up to 128 pinned executions per project survive reset, definition edits, restart and expiry until explicit project deletion. Capacity refuses without pruning. Unlinked ordinary reads retain current ephemeral behavior. Real ExecutionRef, Core canonical recordset fingerprint, raw held rows and rowEvidence commit atomically; public availability follows commit. Existing result receipt digest remains distinct. Opens take the complete Core RowEvidenceSelector, recheck rights before conditional responses, return exact held rows and never rerun. SQL NULL business evidence cells stay NULL. Original log bytes/parsed log rows/indexes never enter database records; eligible immutable artifact identities are not direct-log read proof.

Host wiring must explicitly opt in `ConfigureShippingSQL` and `ConfigureShippingSessionContext` with the same actual DetectiveService/native session mount. The host context authorizer uses `AuthorizeShippingSessionScope` to admit current or bounded retained generation identities under current source rights. Private Demo remains creator-only; collaborative personas require actual native shared-project contacts plus current environment/source publication. Configuration is a bounded training capability, not an invoice/public-source fallback. Existing `HostedProjectEnvironmentBinding` adds explicit `NativeSources: []string{"shipping-working-copy"}` for a shipping-only paid environment. At least one valid physical or native binding is required; empty/unknown/blank/wildcard/duplicate native declarations refuse. Existing physical source validation/delegation remains unchanged. A native declaration alone grants neither the adapter nor publication: the operator configures the profile, current paid project/contact/environment rights remain required, and a current persisted publication must exist. No unrelated OVDB origin is invented. Cloud must explicitly parse/wire this new host DTO; no default enablement is implied.

Authenticated transport adds POST `shipping/publication`, GET `shipping/context-scope`, POST `shipping/evidence/open`, GET `shipping/check-run`, and GET `shipping/execution` below `/v0/datatug/`. Query/Check requests add optional `evidence` with retention `project-pinned`, actual Incident ref, optional Case ID and native context IDs/versions/scope/selected binding. Check-run cold open returns the actual retained run, source pin, selected manifest and exact node results; execution and row-selector opens never rerun. Every read reauthorizes before considering cache state. Failed producer or receipt-replay authorization returns no protected response, including internal service calls; an error never accompanies retained rows or a run advertised as available. Historical Case identity/version remains retained; later Case deletion, unlink or progress does not erase admitted Incident evidence. Current Resolve/criterion link validation is a separate capability. Canonical envelope/evidence names and semantic duplicate rejection prevent case aliases or browser manifest assertions.

Recovery tests construct Carrier assignment through actual authoring APIs as a test-only blueprint. Recording bootstrap must seed only the existing Request received Check; it must not secretly precreate the Check shown as new.

This slice does not import the shipping definitions into demo bootstrap or publish Northwind PostgreSQL; those separately owned integrations must use actual current grants and cannot substitute SQLite for Northwind. This slice does not implement direct-log serving, MeaningGraph publication, UI, atomic Resolve or whole journey readiness.

## Dependencies

- shipping-working-copy

## Acceptance Criteria

- **AC1 Publication and rights:** Given an initialized native source and current writer, when publishing/revoking/retrying, then actor-bound conditions and receipts are atomic; foreign/revoked actors, wrong environment, altered retries and unknown aliases fail closed.
- **AC2 Common acceptance:** Given ordinary query, Check and saved board on the same source, when admitted, then all use the shared current-policy boundary and Check nodes retain one immutable source pin; correction/reset cannot retarget an accepted operation.
- **AC3 SQL isolation:** Given actual fixture bytes, when executing admitted SQL, then joins/read-only CTEs and exact named typed inputs work; mutation/stacking/ATTACH/PRAGMA/transaction/extensions/system/tablefunction/unsafe function access, undeclared parameters and time/row/byte overflow refuse publication.
- **AC4 Context authority:** Given Run and attach to Incident, when accepted, then actual native Incident/session/Bag/applied-slot/entry records and any explicitly supplied Case determine immutable inputs/manifest. Missing/draft/mismatched/revoked context refuses without sharing arbitrary private content.
- **AC5 Durable evidence:** Given retained project evidence, when another current contact opens after definition edit/restart/reset, then exact original rows/definitions/pin/manifest/actor remain without rerun. Revocation at accept/execute/finalize/open/conditional-read refuses content; 128 cap never prunes.
- **AC6 Real sidecar:** Given retention commit, when returning Result, then actual ExecutionRef and Core FingerprintRecordset bind exact typed held row keys/slots/source generation; malformed scope/ref/fingerprint selectors refuse and NULL business cells remain unchanged.
- **AC7 Recovery proof:** Given the same Check definition and real SQLite, baseline receipt is green, assignment red, correction-only still red and explicit deterministic replay green for11045, then fresh11062 uses distinct context/run. No hidden partner call/physical shipment is claimed.
- **AC8 Incident-first baseline:** A standalone actual shipping Requestreceived Check can pass and attach its actual persisted CheckRunRef before any Case exists. Cold authorized IncidentEvents plus Check-run inspection preserve outcome/version/source/context/node proofs; retries append one note. A Case is created only by a later explicit action. Supplied Cases remain strictly matched. Core compatibility AssetRefs excludes execution/CheckRun refs; the conversation event refs are authoritative.
- **AC9 Consumer gates:** Actual native DALGO, SQLite, authenticated HTTP and two-instance/race tests prove atomic receipts/pins/capacity and historical opens; exact-head CI/raw zero-uncovered/lint/vet/gosec gates apply. Direct log serving/provider deployment/full browser journey remain independent gates.

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/feature-specification*
