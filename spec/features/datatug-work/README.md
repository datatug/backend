---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: DataTug Work

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/datatug-work?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/datatug-work?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/datatug-work?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/datatug-work?op=request-change) |
Version 2, 2026-10-23. Implementation specification and delivered architecture; executed acceptance, exact source revisions and boundaries are recorded in [delivery.md](delivery.md). The independently approved [version 2 decisions](review.md) are authoritative where they refine the initial inventory/design below.

**Source Ideas:** —

## Index

| Feature | Description |
|---|---|
| [Evidence](evidence/README.md) | Retained validation records and their stated limits. |

## Summary

One project-scoped WorkItem represents an Incident, Detective Case or operational Task. Team leads retain accountability while developers investigate and remediate using existing DataTug context and evidence tools. Optimize repeat operational use first, team adoption second, monetization third. Checks, Watches, Queries and dashboards remain artefacts. Postmortem has no implementation in this delivery.

## Current-state inventory

Inspected repositories: `datatug/backend`, `datatug/datatug-core`, `datatug/datatug-apps`; read-only product documentation in `datatug/backstage` and `sneat-co/sneat-specs`. All source changes use the separate `datatug-work` WB worktrees. Companion [decisions](decisions.md), [delivery and acceptance](delivery.md) and review records belong to this version.

| Concern | Actual implementation | Gap / preservation requirement |
|---|---|---|
| Incidents | Core `pkg/incidents/model.go::Incident`, `Fold`, `task4_context.go`; backend `facade4datatug/detective_incident_store*.go::HostedIncidentStore`; UI `incidents/models.ts`, `pages/incidents`, `detective/hosted-incidents-page.component.ts` | Preserve event sequence, typed facts, promotion/rejection history, evidence-backed resolution, uncertain retry handling and incident conversation. Shared metadata currently lacks accountable owner, assignees and deadline. |
| Cases | Core `pkg/detective`; backend `models4datatug/detective.go::DetectiveDocument`, `facade4datatug/detective*.go`; UI `detective/models.ts::DetectiveCase`, `cases-page.component.ts` | Active/closed/archived and reopen exist, as do closure reasons, scenarios, runs, evidence, findings and multiple incident refs. Case context is a legacy flat map. |
| Native Context Bag | Core `pkg/sessioncontext/contracts.go`, `service.go`, `dalgo.go`; backend `api4datatug/http_session_context.go::NewSessionContextRouteOptions`; UI `session-context/session-context-contract.ts`, `SessionContextApiService`, `SessionWorkspaceService`, `SessionWorkspaceShellComponent` | Named bags, structured subjects, immutable revisions, explicit apply slots, environment/identity scope and optimistic versions exist. `Service.session` enforces `Session.Owner == Principal.Actor`. Generic collaboration, parent inheritance and propagation do not exist in this implementation. |
| Other context | Incident `CanonicalContext` aliases investigation context; legacy UI `investigation-context.service.ts` | Three representations must not become four. Preserve old facts/history; reuse native bags for shared work. Do not pretend an arbitrary Session ID grants collaborative access. |
| Persistence | Session `DALRepository.Transact`; hosted `SharedProjectService` and `DetectiveService`; core project filestore/dalgostore | Hosted Context Bag already uses mounted operational Firestore even for registered GitHub projects. Git project storage is not operational concurrent storage. DALGO queues session writes until all reads finish. |
| Authorization | `shared_project_query.go::readSharedProjectQueryAccess`, `shared_project_role_authority.go`, `models4datatug.ProjectRoleCatalog` | Current active contacts, reciprocal project linkage, owner/contributor/viewer roles. Assignment authority is distinct from query execution. Existing query admission must not become Work's sole permission model. |
| Demo | Detective private demo admission is bound to its creator and pinned template. `e2e/hosted-incidents.spec.ts` intercepts backend calls. `context-bag-provider.spec.ts` uses real native CLI when enabled. | Existing hosted browser tests are not evidence of collaborative persistence. A two-person acceptance fixture must exercise actual project membership, rather than weaken private demo authority. |
| UI | Angular 22/Ionic/Nx; `AGENTS.md`, `docs/testing-workflow.md`; project routes/menu and user saved-project list | Signals and OnPush, Ionic controls, existing routing/title patterns. Saved project references are discovery hints, never authority. |
| Watch | Published Core PR #409, source `datatug-watch-project` at `d937c0c79747b5837527bb0200dbe8479669d158`, modifies `pkg/datatug/project*.go` and project persistence adapters | User confirms Watch runs on another machine. Its checkout and unpushed changes are inaccessible here. No combined regression claim until a reachable reviewed Watch revision is available. |

## Personas and journeys

The lead owns the outcome, sets urgency and deadlines, delegates investigation, accepts findings and resolves the incident. The investigator receives assigned work, inspects context under their own data permissions, enriches a child bag and attaches evidence. The operator receives a remediation Task linked to the source issue and an existing Check/Watch/Query. A viewer follows progress without mutation rights.

The primary journey is Incident → delegated Case → remediation Task → evidence review → independent closure of each item. Independent Cases and Tasks remain first-class. The existing Northwind order 11045 is test content only; no domain-specific product components or branches are permitted.

## Domain and lifecycle

### REQ: canonical-item

Stable identity is `(spaceID, projectID, id)`, with opaque path-safe ID, immutable type discriminator (`incident`, `case`, `task`) and monotonically increasing version. Shared fields: title, description, creator, created/updated UTC time, accountable owner, assignee IDs, primary assignee, priority, optional due timestamp, closure criteria, closure summary/actor/time, context-session association and parent-context policy. Multiple assignees are allowed, capped at 20, unique, with a primary assignee required whenever nonempty. Assignment never grants project membership, database credentials or source access.

Composition carries Incident severity/impact/detected/reported/resolved timestamps and legacy evidence references; Case scenario/run/evidence/finding references; Task acceptance criteria. No Postmortem discriminator is accepted yet. Adding a future type requires one registered lifecycle/extension implementation and corresponding API/UI support; unknown types fail closed.

Common categories are `open`, `active`, `done`, `archived`; they are derived from type-specific status, not independently writable. Overdue is derived at read/render time: a due timestamp earlier than now and category not done/archived. Store UTC; edit with local timezone clearly shown. Clearing a due date is an explicit mutation.

| Type | Status and legal transitions |
|---|---|
| Incident | open → investigating/mitigating; investigating → mitigating/recovering; mitigating → investigating/recovering; recovering → investigating/resolved; resolved → watching/closed/investigating; watching → investigating/closed; closed → investigating. Resolution requires summary and the existing evidence/criterion validation when a criterion exists. Closure retains evidence and related items. |
| Case | active → closed/archived; closed → active/archived; archived → active. Closing requires a reason. Reopen records actor/reason and clears active closure metadata while preserving history. |
| Task | open → in-progress/cancelled; in-progress → blocked/done/cancelled; blocked → in-progress/cancelled; done/cancelled → open. Completing requires a summary and acknowledgment of configured criteria. |

### REQ: relationships-and-history

One typed relationship record has stable ID, project scope, source WorkItem and target `{kind,id}` with relation `parent`, `related`, `blocks`, `duplicates` or `reference`. Implemented artefact resolvers accept query/check reference links. Watch/dashboard remain explicit extension targets; their authoritative lookup is not yet exposed to Work, so those links fail closed and are hidden in the form. A Case can relate to multiple Incidents and an Incident to multiple Cases. A child has at most one parent, selected independently of other links. Reject self links, duplicate normalized edges, parent cycles and foreign-project targets. Reverse navigation queries the same edge; it does not maintain independent mutable copies. No cascading deletion. Initial delivery archives items and retains references; missing artefacts render unavailable without revealing hidden metadata.

Versioned comments and append-only activity record server actor/time, action, changed field names and safe reference IDs. Assignment, owner, status, deadline, context association, proposal acceptance and links all emit activity in the same transaction as their item mutation. Never include bag values, source rows or credentials in audit or reminder payloads. Comments are plain text and rendered escaped; clients must not put secrets in comments.

## Context Bag integration

### REQ: existing-context-authority

Work associates native Session Context Bags; no parallel value schema/store. Existing private sessions remain private. A deliberately introduced Work-owned session policy must bind a session to exactly one WorkItem and require current project access on every read/write. Assignment is not this policy. The actual actor remains Principal.Actor for attribution; never impersonate the session creator to bypass `Service.session`. Native execution still checks environment/source permissions and existing immutable input pins.

Native session sharing and lifecycle need a reviewed Core extension before Work can attach collaborative bags. Work-created sessions must not appear as the creator's private sessions or silently become accessible merely because the same project is selected. Existing personal sessions are not promoted into Work in this slice. Work-owned sessions are created through authorized Work commands; selected Work values can be copied explicitly into an actor-owned private execution session, where they remain unapplied until reviewed and applied. Old private sessions gain no visibility.

### REQ: inheritance-and-propagation

Child creation offers snapshot (default) or follow-parent. Both copy the parent's current qualified entries into corresponding named sets, retaining immutable source/bag/revision provenance under the child's authorized session. Snapshot remains independent. Follow-parent is an explicitly refreshed copy: it never silently changes applied query inputs. Local enrichment stays in child bags; refresh preserves local overrides and surfaces conflicts. Missing or archived parents block refresh/proposal acceptance; the last explicitly copied values remain identifiable as inherited history. There is no hard-delete API. Current project and environment/source authorization is required to read or apply child context, including retained copies. Source revocation fails closed; assignment cannot restore that access.

Explicit proposal pins source and destination revisions, selected entries, proposer and recipient item. A project-authorized owner/lead reviews differences and accepts with destination CAS; stale destination or changed source invalidates acceptance until reviewed again. No automatic bidirectional synchronization. Both items receive metadata-only activity. Archived items reject context mutations until reopened; revoked access blocks proposals and acceptance. Current environment/source authorization protects all values in a bag; the existing Context Bag model has no separate per-value secrecy label. The editor explicitly states the authorized project audience. Context values never enter audit, email, reminders or public links; adding assignment does not grant source access.

## Permissions, API and consistency

### REQ: authorized-http

All mutations use authenticated HTTP. Backend derives actor from verified identity, checks current project/contact linkage in the mutation transaction, validates all target users and resources in scope, and enforces role/action rules. Viewers read; contributors create and execute assigned work; owner or existing project assignment manager changes accountable owner and assignees. Contributors may update their own assigned item's description/status/evidence and comment. Lead/owner controls incident resolution and parent proposal acceptance. Read access and source access are evaluated independently; permission failures never return hidden target details.

`GET /v0/datatug/work/items` accepts project scope plus bounded cursor/filter parameters. `GET .../item?id=...` returns the item, legal transitions, caller capabilities and `relatedItems` (current same-project ID/type/title projections for readable relationship navigation). Titles are derived from canonical records inside the authorized read transaction, not persisted on links. Missing restored targets retain their stable-ID fallback; other target read failures fail closed. The 200-live-link bound also bounds metadata read cost. `GET .../context?id=...` reads the native bag snapshot; `GET .../activity?id=...&cursor=...` pages immutable history. `GET .../artifact-links?kind=check|query&id=...&folder=...` returns authorized reverse relationships. `POST .../actions` accepts an action-specific strict payload, operation ID and expected version. Actions are `create`, `edit`, `transition`, `comment`, `link`, `unlink`, `context`, `propose-context`, `accept-context`, `cancel-context`, `reject-context`, `refresh-context`, and `execution-snapshot`. Assignment is part of the shared edit draft; delegation uses create with parent/version/inheritance. Cancellation by the proposer and rejection by the target owner/manager dismiss stale proposals without reading context values. Invalid shapes/IDs return 400, access denial 403, unavailable IDs 404 only after scope admission, stale version/replay mismatch/invalid transition 409, unsupported store 503. An existing legacy inventory without a migration gate returns 409 `work_migration_required` on canonical creation; a new empty project establishes its ready gate in the create transaction. Same actor/scope/operation/payload replay returns the committed receipt. Unknown fields and ambiguous repeated query parameters are rejected.

My Work starts from identity's known project references, queries each through current authorization, and aggregates owner/assignee membership with bounded pagination. A removed project disappears and clears retained context. One failed project must not imply no work; show partial-result and retry state. No unscoped collection scan or client-side security filtering.

## UI information architecture

### REQ: operational-workspace

Project navigation adds Work while preserving Incident and Detective entry points. My Work is reachable from signed-in navigation. A compact toolbar offers search, type segment and New action. Filter controls cover owner, assignee, status, priority and due/overdue; My Work also shows project. List rows use Ionic items with a strong title, type/status text, owner/assignee, deadline and priority. Avoid oversized hero blocks, decorative metrics and a generic sprint/board UI.

Details use available width: narrative, relevant type tools, Context Bag and activity beside compact accountability/relationships on desktop; narrow viewports put accountability and delegation before the longer context/evidence content. Shared create/edit controls use Ionic labeled inputs, selects, datetime and validation. Delegate Case/Create Task are contextual incident/case actions. Relationships navigate in both directions. The existing bag drawer remains the context editing surface with visible inherited/local provenance and apply/refresh states. Specialized evidence/scenario/incident resolution tools remain recognizable and use canonical metadata controls.

Follow the [Sneat UI bible](https://github.com/sneat-co/sneat-specs/blob/main/standards/frontend-ux/README.md), particularly page-layout, cards, forms, lists, flows and states. Native Ionic components, no card nesting, exactly one `ion-item-divider color="light"` header per card (warning/danger for exceptional states), accessible labels, keyboard operation, visible focus, touch targets, semantic color plus text, no horizontal overflow at 390 px. Use signals/OnPush and existing page titles/menu conventions. Loading, empty, filtered-empty, denied, unavailable, saving, retryable failure and stale-version states are required. Preserve unsaved edits on 409 and show reload/review, not silent overwrite.

## Non-goals

Postmortem forms/routes/generation/publishing/recommendations/sharing; sprints, boards and story points; new Watch scheduler/delivery service; changing Watch leases/coordinator/runner; changing artefacts into WorkItems; replacing query execution or data authorization; Git as high-frequency collaborative database; public work/context sharing.

## Acceptance Criteria

The numbered scenario and requirements map to concrete automated and real browser evidence in [delivery.md](delivery.md). A reviewed design or mocked browser route is not acceptance. This feature stays Draft until implementation, migration, real persistence/security checks and narrow/desktop browser journeys pass.

## Open Questions

Independent architecture review must settle the native private-session to collaborative Work policy, atomic binding/inheritance boundary, and legacy metadata migration before implementation. The remote Watch revision must be available before combined integration can be claimed.

---
*This document follows the https://specscore.org/feature-specification*
