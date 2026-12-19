---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Shared project assets

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/shared-project-assets?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/shared-project-assets?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/shared-project-assets?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/shared-project-assets?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

An authenticated owner saves a board or entity in the same Space-owned project used by incidents, checks and queries; a fresh read returns it through the real Go ProjectStore. Subsequent rights revocation makes it unavailable without leaking protected references or body.

## Problem

Firestore board/entity reads currently return501 while hosted investigation/query data uses an existing Space/project. A parallel demo store or hidden project switch would break the shipping investigation's shared identity and authority.

## Behavior

### REQ: projectstore-and-authority

Use the existing authenticated Sneat API, Detective/shared-project admission and DALGO transaction. Construct item-only Core ProjectStore at NewSharedProjectRecord(space,project).Key(), never a browser path. Actual Core Load/SaveBoard/Entity is the persistence boundary. The public original and unsupported GitHub mutation paths retain their protection. Parent ownership metadata is never changed by this store.

### REQ: api-and-atomic-save

POST /v0/datatug/boards/save_board and /entities/save_entity accept storage=firestore,spaceID,project,environment,operationId, exactly one ifNoneMatch(create) or ifMatch(update), and board/entity. Return the saved DTO, revision and receipt. In one RW transaction all current grant/service/environment/reference checks, receipt/condition/capacity reads occur before the first write, then actual store asset and scoped durable actor/operation receipt commit together. Retry rechecks current rights and recursively referenced query/source permissions before returning the exact accepted response. Receipt decoding preserves exact JSON numeric values, validates the stored response and canonical revision, and never rounds integer bindings on retry. Changed payload or stale/create/update condition returns409. Bound100assets,256KiB each,2MiB lists.

### REQ: current-read-policy

Existing board/all_boards/entity/all_entities routes dispatch by storage. Firestore metadata reads require authenticated storage/spaceID/project/environment; detail also requires id. Preserve existing Core body/list shapes; detail returns ETag and X-Datatug-Asset-Revision. Every board detail/list read resolves ALL recursively referenced saved queries and current source/environment rights BEFORE returning content, ETag or304. Deletion, revocation or environment changes fail closed with existing denied/unavailable taxonomy; no partial or empty-success availability claim. GitHub public contracts remain unchanged.

### REQ: safe-definition

Use Core Validate and strict recursive decoding. Apply the same supported parameter-definition types, default-value checks, duplicate-ID refusal and legacy inline-lookup refusal to board.Parameters and every recursive SQL/chart/tabs WidgetBase.Parameters. Admit existing Core SQL widgets with saved query IDs, chart saved-source IDs including timeline/heatmap, and recursive tabs; reject HTTP, inline SQL, cached rows, result receipts and unknown nested fields. Resolve each saved query in the same project; validate query parameter existence, type/cardinality, board-parameter binding and constants without executing it. Definitions do not confer source write rights. Entity persistence is structural metadata, not MeaningGraph relationship publication.

## Acceptance Criteria

### AC: save-fresh-read

Given an authenticated writable project, when a board/entity is created, updated and read by a fresh store/API, then its canonical Core DTO/revision survives under the same project root, including v61charts; unrelated Space/project and shared-original writes are refused.

### AC: current-reference-rights

Given a saved board with nested tabs/charts/SQL query refs, when its query is deleted, source admission revoked or environment changed after save, then detail, list and identical receipt replay all refuse without protected body/reference leakage. ETag/If-None-Match cannot bypass checks. Restoring rights permits the same accepted operation to return its original result.

### AC: atomic-conflict

Given concurrent creates/updates and retried operations, when conditions or payloads conflict or a transaction fails, then409 or the existing explicit failure is returned and asset/receipt do not partially commit. Authority, reference, receipt, capacity and condition reads precede writes.

### AC: shape-and-limits

Given unknown nested SQL/chart/tab fields, inline SQL/results, invalid query bindings, malformed IDs, unsupported storage, oversized bodies/lists or101assets, when read/saved, then they fail explicitly without truncating or executing queries. Signed-out/foreign users cannot read or write.

### AC: explicit-demo-paid-composition

Given the host configures ConfigureBuiltinDemoAndPaidEnvironments with its paid provider, when a caller uses the built-in Demo, then only current readDemoProjectAccess proof in the serving transaction plus the exact built-in template pin grants the immutable demo catalogue for environment demo. Foreign/revoked actors, wrong scope/environment/linkage/template and unknown shipping aliases refuse. Paid requests still delegate to the configured provider; its failures/denials never select Demo. ConfigurePaidEnvironments retains strict provider behavior. Real save/detail/list/replay and conditional-read revocation tests must use this intended composition.

## Review

[review r1 shipping-flow-integration assets] Independent Sol design review found blockers0 majors1. Accepted and fixed in this contract: current referenced query/source/environment rights must be recursively revalidated on every board detail/list read before ETag/304, save and receipt replay. AC:current-reference-rights requires the full savedboard-to-revocation denial sequence; no findings declined.

Early implementation review accepted and fixed the receipt precision major: strict UseNumber decoding preserves9007199254740993 through save/replay with the same canonical revision. Nested SQL admission uses a method-free strict wire to avoid permissive legacy custom decoders. Real transaction rollback and no-read-after-write regressions cover both assets and receipts. A focused tagged Firestore consumer regression requires one successful different-ID create at99assets, one explicit capacity refusal,100persisted assets, and transactional query refusal after the first write; the actual Backend consumer passed that focused test under race detection against the real Firestore adapter and parent-owned isolated emulator on2026-10-20. Broader exact-head CI and deployed UI acceptance remain separate gates.

Independent exact-head implementation review accepted and fixed the recursive WidgetBase parameter major: SQL/chart/tabs common parameter definitions now receive the same closed policy as board parameters before any query or receipt admission. The permanent paid shared-project Firestore CI selector includes the concurrent-capacity/read-order consumer regression.

Independent composition review accepted and fixed the Cloud wiring gap: an actorless paid-provider wrapper cannot infer Demo authority from owner records or project prefixes. The service owns the positive, private actor-proven route; Cloud only selects the exported composition method.

Production-verifier composition review accepted and fixed the POST body-options defect: POST uses authenticated bounded-content options while GET remains no-content. Real verifier tests keep positive Content-Length intact and exercise the host token-adapter seam; declared and streamed oversized bodies, malformed/duplicate/unknown JSON and signed-out calls refuse. Missing Content-Length is permitted only with the same bounded actual-body read.

## Open Questions

This slice does not establish shared renderer/UI completion, physical MeaningGraph publication, shipping source hosting, correction/replay or Resolve. The complete75-second journey remains pending those owning capabilities and deployed acceptance.

---
*This document follows the https://specscore.org/feature-specification*
