---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Hosted incident conversation

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/hosted-incident-conversation?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/hosted-incident-conversation?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/hosted-incident-conversation?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/hosted-incident-conversation?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Persist authenticated human incident conversation through the existing Incidentius event store, with actual actor/interface attribution, typed resource attachments, retry safety and bounded history. This is one reusable capability needed by the shipping investigation; it does not establish the whole demo's readiness.

## Problem

Hosted incident creation and Case linkage existed, but clients could not append human messages or read an event conversation through authenticated hosted routes. Direct provider writes would bypass project authority and incident sequence/idempotency contracts.

## Behavior

### REQ: authenticated-message

POST `/v0/datatug/detective/incident_action` accepts `type=append-message` with existing storage/spaceID/project/environment/incidentRef/operationId plus required `expectedSeq` and `message{body,assertion?,refs?}`. Case `ifMatch` must remain zero and Case/create fields must be absent. Other incident operations reject message-specific fields. Body is nonblank and at most4000 UTF-8 bytes; refs are bounded at20. Plain text remains text, with escaping owned by the renderer.

The server supplies the authenticated human actor, `via=web` and UTC event time. Assertion defaults to claim; question, hypothesis, observation and inference are allowed. Human messages cannot claim deterministic-result or confirmed confidence. A frozen admitted intent precedes `note.added`; mutation and expected-sequence conflicts return HTTP409. Identical retries return one event, including after an interrupted response; changed payload under the same operation conflicts.

### REQ: typed-attachment-admission

Typed attachments currently admit Core query/check definition refs and execution refs only. The server checks the actual resource under the current project/environment/source authority, including idempotent retry and the event append transaction. Definitions are not check runs. Unknown/unsupported ref kinds fail explicitly; no opaque free-text reference is promoted to evidence. Existing Core artifact identity limits apply: folder-qualified query IDs need their owning Core contract extended before they can be attached. Execution refs resolve through the current authorized snapshot and retain its existing30-minute lifetime; durable evidence retention is separate work.

### REQ: bounded-history

GET `/v0/datatug/detective/incident_events` requires storage/spaceID/project/environment/incidentRef and optionally afterSeq/limit. Default limit50, maximum100. Return `events`, `nextAfterSeq`, `hasMore` in ascending sequence. Cursor means last scanned sequence, including withheld events. Reject future/invalid cursors and repeated or unknown parameters. Apply current scoped fact policy and recheck typed attachment visibility; withhold events with revoked/unavailable referenced resources. The same withheld-event policy removes body/backlinks from compatibility Notes/AssetRefs in incident lists, details and action replies. Deduplicate repeated ref admission within each bounded incident stream. Do not expose caches or browser-direct writes.

### REQ: preserve-boundaries

Reuse authenticated Sneat API/facade, DALGO persistence, HostedIncidentStore.Append and Core event validation. Preserve create/link/start-case, distinct Incident/Case identities and project-space rights. Persona names grant no permissions. This contract introduces no status/Resolve command, source mutation, board transport or semantic publication claim.

## Acceptance Criteria

### AC: persistent-retry

Given an authorized incident, when a user submits and retries a message, then exactly one immutable event survives history reload with server attribution/time. Changed-payload replay and competing expected sequences fail with409.

### AC: scoped-reference

Given typed resource refs, when an unauthorized/missing/unsupported resource is attached, then append fails; after resource revocation, retry fails and history withholds its event while advancing the cursor.

### AC: bounded-read

Given a multi-event incident, when pages are read, then ascending sequence, maximum page size and last-scanned cursor are preserved; foreign users/projects/environments and malformed HTTP parameters are refused.

### AC: attribution-and-shape

Given client actor/time/via or deterministic-result claims and mixed Case/incident version fields, when submitted, then strict decoding/shape validation rejects them; existing incident operations retain their separate contracts.

## Open Questions

Core extension and backend resolver for check-run/physical-record refs, durable evidence retention, evidence-backed resolution, compatible asset transport and shipping workspace recovery remain separate required work toward the full journey.

---
*This document follows the https://specscore.org/feature-specification*
