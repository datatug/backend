---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Shipping working-copy durability

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/shipping-working-copy?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/shipping-working-copy?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/shipping-working-copy?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/shipping-working-copy?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Bounded Space-owned immutable SQLite application revisions and trusted fixture actions; source publication and execution remain separate.

## Problem

Hosted training actions need durable application state across server instances and resets. Instance-local SQLite files cannot provide that durability, and accepted action retries must not rewrite newer state.

## Behavior

Dedicated native records live below the existing server-derived Space/project root. They retain a fixed training source, generation metadata, immutable revision metadata, a separate SQLite byte blob, current pointer and immutable action receipts. No client may choose a parent record path, upload database bytes, submit mutation SQL or select a filesystem/network path.

Only initialize, correction of the supported routing configuration, replay of supported orders 11045/11062, and reset are offered. Their semantics come from immutable Demo commit `38a51dda39d988f2d2bcf23703bd1a969d49f4a3`. Preparation uses real SQLite outside the write transaction. Accepted bytes are closed, sidecar-free and hashed; generation is reflected in the actual workspace state. Fixture business time is independent from real server actor/audit time.

Current project rights are checked before reading receipts or revisions, and again inside the committing transaction. All receipt, pointer, source, capacity and expected-state reads precede the first write. A matching receipt is recognized before rejecting an old expected generation; the returned original receipt is distinct from the current pointer. Reset retains old generations and evidence.

Original immutable logs remain versioned direct files. Only bounded artifact eligibility identities are committed with an accepted revision. This capability does not publish a query source, admit a shipping connection alias, execute user SQL, retain query results, expose log-serving routes, publish MeaningGraph relationships, resolve incidents or establish full journey readiness.

### Authenticated API and persisted identities

The opt-in host seam is `api4datatug.RouteOptions.Shipping`, with the existing `DetectiveService` implementing `ShippingRouteService`. Unbound routes return unavailable.

- `POST /v0/datatug/shipping/action`: strict 4096-byte JSON `{spaceID, projectId, sourceId, operationId, action, expected?, orderId?}`. The source is exactly `shipping-working-copy`. Initialize requires no expectation; correct/reset/replay require `{generation, revision, sha256}`. Only replay accepts `orderId`, an integer 11045 or 11062. Actor/time come from authenticated server context. Every typed object accepts only its exact canonical member names. Unknown fields, lone case aliases and case-folded semantic duplicates (including nested expectation members) are refused, alongside arbitrary SQL/blob/path inputs.
- The response is `{receipt, current}`. The immutable receipt includes actual actor, operation ID, request digest, action, outcome, accepted revision and actual UTC acceptance time. `current` is the separately authoritative current pointer. A semantic second replay may produce `already-applied` without a new attempt/revision; its new receipt still requires current preconditions, rights and available receipt capacity.
- `GET /v0/datatug/shipping/revision?storage=firestore&spaceID=...&project=...&sourceId=shipping-working-copy`: authenticated current revision metadata only. Internal `ReadShippingRevision` may select an explicitly pinned older pointer under current rights; this is not executable-source admission or a public byte-download route.

Native keys start at `/spaces/{space}/ext/datatug/projects/{project}/shippingSources/shipping-working-copy`. Its current pointer and generation count serialize all mutations. `shippingGenerations/{generation}` holds bounded revision/receipt counts; children `shippingRevisions/{revision}` and `shippingApplicationBlobs/{revision}` hold metadata and native byte blobs separately. `shippingActionReceipts/{actor-operation digest}` survives reset under the same source. All records have no expiry or automatic pruning.

The immutable packaged input is Demo commit `38a51dda39d988f2d2bcf23703bd1a969d49f4a3`, base SHA-256 `73f0d871607ee5b24de68b5398c25806f556a3126a31e1865fee79b2881977e0`, schema SHA-256 `df7cbb329274eb7b9365c6215ee5083359a43b9ae6f0ee6b3c5f61ef748bedd5`. Initialization/reset stamp the server generation in actual workspace bytes before computing the accepted hash. The original fixture hash remains separate. Original request/attempt identifiers are qualified by source and generation.

Provider gate: `sneat-co/sneat-firebase/firebase/firestore.indexes.json` must exempt collection group `shippingApplicationBlobs`, field `bytes`, from every index, with actual deployment/readback evidence for the target. No Go tag or source review establishes that provider state. The blob document contains only the bounded byte field, well below the independent 1 MiB record ceiling; revision metadata remains separate and bounded. Existing server-only authorization rules must continue to deny direct client access. No new IAM authority is introduced.

## Acceptance Criteria

- **AC1 — Native bounds:** Given a Space-owned project, when an action is admitted, its server-derived native storage contains at most 512 KiB raw SQLite bytes per blob, four generations, sixteen revisions per generation and thirty-two action receipts per generation. Blob bytes are excluded from indexes and each serialized record independently fits the provider limit. Capacity refusal writes nothing and never prunes history.
- **AC2 — Current authority:** Given foreign, revoked or invalid actor/project linkage, when metadata, old revisions, new actions or receipt retries are requested, current read/write rights fail closed before returning protected state. Public originals remain read-only. New source execution admission is not implied by mutation authority.
- **AC3 — Atomic transition:** Given valid expected generation/revision/hash, when preparation succeeds and authority/current pointer still match inside the transaction, blob, revision metadata, pointer, receipt and eligible artifact identities commit together. Injected write failure, changed current state or revocation commits none of them.
- **AC4 — Retry identity:** Given a successful operation, identical retries return the same original immutable receipt after current authorization. Changed payload with the same operation ID conflicts. A retry after reset never rolls the current pointer backward. Different operation IDs racing on one expectation have at most one winner.
- **AC5 — Trusted recovery:** Given exact pinned base bytes, correction changes configuration to 18 while retaining the generation and leaves assignment unaccepted. Explicit supported replay records deterministic processing and one accepted assignment; it does not claim a partner call or physical shipment. Unsupported orders fail. Reset restores pinned baseline semantics in a new actual generation without changing old bytes.
- **AC6 — Durable real bytes:** Given a committed revision, fresh service instances recover its exact hash, metadata, receipt and eligible artifact identities through actual DALGO records; materialization opens actual SQLite without WAL/journal dependencies. Corrupt, oversized, schema-mismatched or hash-mismatched inputs fail before publication.
- **AC7 — Direct logs:** No original log bytes, parsed log rows or new log indexes are stored in SQLite or Firestore. Original immutable artifacts retain their exact packaged bytes and only become eligible with the matching accepted replay. Preserve the exact independently authored fixture business events and their original direct-file provenance. Database event queries are not direct log reads.

### Review correction

Independent review of candidate `0ddb1ab` found that standard Go struct decoding accepted case aliases and semantic duplicates such as `action` plus `Action`. The transport now requires an explicit canonical field schema for both action and expectation objects and reuses Core `apicontract.DecodeStrict` for target-aware duplicate/type/trailing validation. Actual authenticated HTTP regressions cover the override and scoped/nested aliases. This major was accepted and corrected; it was not waived.

The security scan additionally identified a variable-path output read (G304). Closed output and sidecar validation now use a private `os.Root` capability with fixed `application.sqlite` basenames; escaping symlinks are refused. No scanner suppression or CI exclusion is used.

## Open Questions

The reviewed design preserves exact fixture business-event provenance and permits an already-applied receipt without a new attempt/revision. Provider index exclusion for the byte field requires owning deployment configuration and evidence; a Go struct tag is not sufficient. Provider publication, SQL execution, retained evidence and full recording acceptance remain open in the owning cross-repository journey.

---
*This document follows the https://specscore.org/feature-specification*
