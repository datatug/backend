---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Shared cloud Watch coordinator

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/cloud-watch-coordinator?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/cloud-watch-coordinator?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/cloud-watch-coordinator?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/cloud-watch-coordinator?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Shared authenticated Watch coordination over the project Firestore database, with transactional DALGO leases and durable queue wakeups.

## Problem

Cloud project members need Watches without operating their own Coordinator. Firestore is already the hosted project store; the SQLite coordinator protocol and evaluation engine must remain reusable. A shared cloud deployment must preserve current project authority, source admission, private observations and notification consent across restarts and duplicate queue deliveries.

## Behavior

### User journey

1. Alice opens Watch in an existing shared Firestore project and is authenticated using her current DataTug session. The UI shows her current project/environment permissions without a second credential prompt.
2. Alice creates a personal or shared Watch from an admitted Check. Bob independently subscribes to a shared Watch; Carol cannot read Alice's personal Watch.
3. An authorised operator enrolls a Runner for a precise project and environment. The Runner keeps monitored source credentials locally and makes outbound requests.
4. Nobody needs to keep the browser open. A scheduled task wakes the Coordinator, which creates one logical due job. Concurrent runners race through the same durable claim/lease protocol.
5. A Check or query edit commits a source revision and a durable change event. A queue wakeup reconciles dependent Watches. Even before that event arrives, obsolete claims/results fail current source admission.
6. A real condition transition commits its accepted result and notification events together. Independent subscribers receive their chosen available channels, with private delivery outcomes.
7. A restart, duplicate task, expired runner lease or lost acknowledgement preserves durable history and does not create duplicate logical jobs or inbox events.

### Storage and authority

Reuse the cloud host's existing DALGO Firestore database instance (the DALGO logical ID is `sneat`; its supplied SDK client uses physical Firestore `(default)`). Deployment owns its credentials and lifecycle. Project-scoped stores borrow it; closing one store must not close the shared client.

Bind logical Watch authority to the canonical Space-owned project identity, preserving Space, project, environment and namespace. Physical Watch state lives under the existing server-only `spaces/{spaceID}/ext/datatug/detectiveProjects/{opaqueProjectScope}/watchCoordinators/{namespaceHash}` subtree; it is never stored below client-readable `projects` documents. Verified-account channel quotas share the server-fixed `datatug-cloud` namespace below the separately denied global `ext/datatug/watchControl/accounts/watchAccountNamespaces/{deploymentHash}` extension path, so switching Spaces or projects cannot reset the account allowance. Never substitute the legacy private cloud root for a Space-owned project with an equal project ID. Browser mutations continue through authenticated backend endpoints; no direct Firestore client writes are introduced.

Use a published DALGO Firestore adapter whose query reads remain inside the transaction. Firestore requires reads before writes: the Watch storage boundary buffers supported changes, exposes read-your-writes to the existing state machine, and flushes only after all authoritative reads. Bound reads, writes, bytes and transaction duration. Fail closed without partial commit on overflow.

Read current project/contact roles, runner grant and relevant source admission in the transaction. Authentication alone, a cached editor flag or runner registration alone grants no project/source access. Check owner authority and source revision again when claiming, renewing and accepting results. Provider account-status verification is an additional check, not an atomic Firestore guarantee.

### Queue and scheduling

Use the existing authenticated Cloud Tasks integration for bounded project reconciliation, due evaluations and delivery draining. A message carries identifiers, revision and event ID, never database credentials or query results. Persist the change event with the source mutation; publish from the durable outbox and retry publication. The consumer rereads authoritative state and acknowledges only after durable processing. One per-project generation and authoritative tick ID coalesce future wakeups; stale tasks cannot start another recurring chain. Accepted results, explicit delivery retries and consent changes stage their own transactional wakeup. Successfully queued but unconsumed work is republished after a bounded retry deadline. Pending/queued events have no TTL; terminal history expires seven days after acknowledgment.

Pub/Sub remains a compatible event transport when several independent consumers need the same change. Firestore/Eventarc triggers are another possible relay, but neither ordering nor a single delivery is assumed. Transactional source checks and fences provide correctness independently of queue timing.

A periodic bounded catchup sweep recovers unqueued events and due work. Cloud Run may scale to zero: no scheduling guarantee depends on a background loop surviving after a request. Separate durable job generation from runner assignment. Coalesce repeated change wakeups without dropping the newest revision. Source events carry a durable cursor through bounded pages of at most twenty project Watches. Each page reuses the authoritative Check/query/validator dependency graph and updates only affected source pins; no unbounded project scan runs in one queue callback.

### Compatibility and delivery

Reuse the existing Watch state machine, Core Check evaluation, source admission, notification outbox and runner protocol. A remote runner receives an immutable admitted execution bundle, not separately fetched mutable Check/query snapshots. Source credentials remain bound to the runner's authorised environment. A source edit blocks the affected Watch with `source_changed` until an explicit save or baseline reset admits the current revision. Old completion remains fenced even before the source-change task arrives. Bundle materialization shares the same read transaction as current claim, enrollment and source authorization.

Keep the self-hosted manifest endpoint and credential flow. Select hosted Firebase authentication only from a validated shared cloud project reference and trusted app API configuration; never send a Firebase token to a manifest-selected URL. Fence pending UI responses by account, Space, project and environment and clear private state when any changes.

Email remains free within limits, SMS requires current paid entitlement, and Telegram uses the authorised runner-owned bot. Validate current subscriber access and channel eligibility before delivery. External delivery remains at least once after ambiguous provider acknowledgement; no exactly-once execution/delivery or HA claim is made without corresponding evidence.

## Acceptance Criteria

- [ ] Real Firestore emulator tests exercise the published DALGO adapter with simultaneous independent clients: single active claim, lease expiry, fencing, duplicate completion, restart and scheduler deduplication.
- [ ] Atomic rollback and read-before-write behavior are proven; transaction retries cannot reuse mutated callback inputs/results or leak external effects.
- [ ] Project, environment, personal/shared and subscriber boundaries hold for Alice, Bob and Carol; revoked ownership/runner/source grants deny subsequent operations.
- [ ] Duplicate and out-of-order change events cannot resurrect deleted Watches, accept obsolete source results or emit duplicate logical notifications. Publisher and consumer crashes recover through the durable event and catchup paths.
- [ ] Work per transaction and queue callback is bounded; many Watches and historical runs cannot make all scheduling fail or cause full-tenant polling scans.
- [ ] Browser flow uses existing authentication, supports narrow screens, clears pending private responses after scope/account changes and never sends cloud tokens to arbitrary endpoints.
- [ ] Actual registered Runner evaluation reuses admitted Check/query infrastructure and produces persistent inbox and test-provider email delivery.
- [ ] Existing SQLite self-hosted Watch tests and relevant project, Check, CLI and source-access regressions pass.
- [ ] Independent architecture/security/concurrency review has no blocking findings; code, runtime configuration and reproducible evidence are delivered together.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
