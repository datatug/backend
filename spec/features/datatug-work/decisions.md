# DataTug Work decisions — version 2

## D1: operational persistence

Reuse the existing mounted operational database and DALGO transaction layer. Hosted Firestore already stores private working sessions for Firestore and registered GitHub source projects (`http_session_context.go`). Project Git files remain source configuration, not collaborative update journals. Local profiles use the existing mounted transactional engine only after its actual adapter is proven; unsupported profiles report a capability failure. Hosted operation requires connectivity; offline UI may retain an unsent form, never claim a successful mutation. Do not replay silently after membership changes.

Work item, receipt, activity and relationship changes must commit together. Idempotency binds actor, project, action and payload. Expected version plus transactional current-grant reads prevent lost writes and revoked-assignment races. Multi-item operations read every affected head before writes. Record-level documents avoid whole-project state replacement. Queries are bounded and paginated. Migration locks/admission versions prevent simultaneous legacy and canonical writers.

## D2: canonical metadata, retained specialized history

WorkItem becomes the only mutable source of title/description/accountability/status/deadline. Migrate existing Case/Incident records once with deterministic identity mapping, checksum/count manifest and original payload/history preservation. Type-specific records keep scenarios, runs, evidence, facts and incident events; remove duplicated shared metadata or render it as an explicit derived compatibility view during the migration commit, not a second write authority. Legacy specialized routes must route all shared mutations through Work rules after cutover. The old input map and Incident fact/promotion history are meaningful data: preserve and explicitly import qualified values where mapping is provable; unmappable values remain visible historical evidence, not silently applied context.

Before migration, export source documents and versions. Dry run reports IDs/counts/conflicts. Repeat run with identical input is idempotent; changed source version aborts. Deploy new readers and mutators with migration admission together. Rollback restores the old snapshot only with writes quiesced and export of post-cutover changes; do not roll back to a stale writer while Work mutations continue. No destructive reset of user evidence. Demo rebuilds are limited to explicitly disposable fixtures.

## D3: relationship authority

Use one project-scoped edge, normalized for symmetric related/duplicate links and directed for parent/blocks/reference. Maintain indexes transactionally or query a bounded project edge collection. No cross-project edges in the first version: future sharing needs independent visibility checks at both endpoints and redacted reverse navigation. Support many Cases per Incident and many Incidents per Case; context parent is a separate single-parent policy. Archive rather than hard delete in this delivery.

## D4: Context Bag extension is a security change

Core currently treats session owner equality as an independent security invariant (`sessioncontext/service.go::session`). The generic Authorizer is insufficient to grant a collaborator access. A change must preserve default private semantics and add an explicit Work policy backed by current Work/project authorization. It must also cover native run ownership, stored snapshots and recovery, rather than changing one read predicate. Never synthesize the creator principal. Existing bag/revision/value/apply contracts are retained.

Snapshot inheritance is the initial default because applied inputs are already immutable. Follow-parent means explicit re-read/review/apply with provenance, not implicit live query inputs. Proposal acceptance checks both source and target versions and active source/environment permissions. Sensitive values are excluded from activity and notification seams.

## D5: Watch coordination and extension seams

Watch owns daemon Coordinator/Runner, scheduling, definitions, leases, DALGO coordinator persistence, execution and delivery. Work owns its canonical domain, migration, APIs, context integration and UI. Avoid Core `pkg/datatug/project*.go`, `pkg/storage/*/project*`, Watch packages and CLI command composition until coordinated. Narrow shared API route/menu additions are identified individually, not broad file rewrites. Remote Watch PR #409 is evidence of activity, not approval to consume unreviewed code.

Work persists metadata-only activity with item reference, version, actor, changed field names and timestamp. A future notification adapter can translate those committed records into `work.item.changed` / `work.deadline.changed`; no external event delivery is implemented in this slice. Due reminder dispatch remains a seam; no polling loop, lease or notification delivery is introduced. Future Postmortem adds a type handler and evidence relationships, not a new assignment/context subsystem.

## D6: first-create cutover is transactional

Independent implementation review rejected allowing canonical and unmarked legacy creation indefinitely in the same project. Requiring an operator migration for every empty project would burden ordinary creation. Instead, the first canonical create inventories legacy data inside its transaction: an empty inventory establishes a ready gate atomically; an existing inventory returns actionable `work_migration_required`. Native writers read the same gate. Real Firestore tests prove canonical-first, legacy-first and overlapping schedules cannot leave competing authorities. Existing bounded migrations retain their reserved capacity and resumable cursor.

## D7: readable relationships are derived metadata

Relationships persist stable identities, not copies of titles or status. `WorkDetail.relatedItems` derives same-project ID/type/title from current canonical records in the already-authorized read transaction. This gives the UI useful link labels without stale titles or client request loops. Reads are deduplicated and bounded by the existing 200-edge limit. Missing restored targets retain an ID fallback; malformed/foreign endpoints and other read errors fail closed. High-degree reads can later use a batched DALGO adapter without changing this contract. Directed parent edges are parent source → child target; display labels describe the opposite endpoint, so the parent shows Child and the child shows Parent.
