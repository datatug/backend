# DataTug Work delivery and acceptance — version 1

## Ownership and phases

| Phase | Owner/scope | Exit evidence |
|---|---|---|
| Discovery and spec | Orchestrator; backend spec, read-only Core/apps/backstage | Source inventory, decisions and independent findings |
| Core foundation | Work Core lane: new canonical domain, narrow sessioncontext collaboration/inheritance changes | Domain and privacy/CAS tests; no Watch/project schema edits |
| Backend | Work backend lane: model/facade/API, existing DALGO and project authority | Real adapter CRUD, roles, isolation, concurrent-write and restart tests |
| Migration | Coordinated Work lane: Incident/Case shared fields and specialized adapters | Dry-run manifest, preservation/replay and existing journey regression |
| UI | Work app lane: `libs/datatug/main/src/lib/work`, narrow route/menu/specialized adapters | Nx unit/lint/build and actual desktop/mobile browser evidence |
| Integration | Orchestrator; reviewed exact revisions | Independent security/code/UX review, fixes, final regression |

Core and app lanes each have one writer. Backend work is partitioned explicitly: orchestrator owns Work service/API/integration; native adapter reviewer owns native lifecycle adapters; migration lane owns migration and browser fixture. Review-time tests use separate owned files; production changes require orchestration. No two agents edit the same file concurrently. Shared surfaces are route registration, project role admission, navigation, demo fixtures and dependency pins. Watch code is excluded. Do not cherry-pick unreviewed remote changes. Commit specification before implementation and meaningful code checkpoints before reviews. Record exact hashes/tests and any external blocker.

## Acceptance matrix

Execution is in progress. Automated Work/Shipping Firestore checks and native Watch regression have passed; full browser journey and final coverage/code review are still running. The table below defines required evidence; it is not a blanket passing verdict.

| Requirement / scenario | Automated evidence required | Real browser evidence required |
|---|---|---|
| Canonical types; 1, 3, 7, 11 | Work create/validate/type-extension tests; all three types persisted independently | Create incident, case and task; inspect shared fields and independent bag |
| Owner/assignees/deadlines; 3, 4, 8 | Member/role validation; primary/duplicates; UTC overdue boundary tests | Lead delegates; separate developer identity sees My Work; deadline shown correctly |
| Context; 2, 4–6, 11 | Existing bag named-set/entity preservation; private-session isolation; snapshot/reference/local-overlay; CAS proposal acceptance and revoked-source tests | Order 11045 and environment inherited, local shipment enrichment leaves parent unchanged, explicit acceptance changes parent |
| Relationships; 3, 7, 8 | Duplicate/self/cycle/foreign-target refusal; many-to-many cases; artefact remains artefact | Navigate both directions, link existing Check/Watch/Query without lifecycle controls |
| Lifecycle; 9, 10 | Per-type transition matrix, closure proof/reason, reopen and archived fences | Invalid transition rejected; case close/reopen; incident resolve/close with evidence retained |
| Activity; 9 | Same-transaction event/receipt; actor attribution; metadata redaction | Assignment/status/deadline/comments visible after reload |
| Authorization; 9, 11 | Unauthenticated/foreign/viewer mutations denied; assignee without source access denied; revocation and unknown-field tests | Viewer controls disabled; forbidden response shown without leaked context |
| Persistence/concurrency; 12 | Real mounted adapter transaction rollback; stale write 409; idempotency conflict; restart replay | Two browser sessions compete, one conflict; reload and service restart preserve records |
| Migration; 13 | Manifest/count/checksum, deterministic IDs, repeat run, conflict abort, evidence/history preservation | Existing Incident and Detective entry points/journeys still function |
| Responsive/accessible UI | Shared controls/routes, async zoneless, empty/error/loading/component tests | Desktop and 390 px; keyboard/focus/labels; screenshot; console and network inspection |
| Watch boundary; 14 | Diff ownership check; regressions against reviewed remote Watch candidate | Existing Watch journey operational after deliberate combined integration |

## Browser protocol

Use actual authenticated APIs and authoritative persistent storage. Existing `hosted-incidents.spec.ts` HTTP interception is useful component-flow coverage but cannot satisfy this matrix. Preserve existing native provider journey. Capture application URL, commit hashes, viewport, identity/roles (without tokens), steps, assertions, screenshots and console/network failures. Run the required scenario against an existing sample project; if its private demo grant cannot admit a second user, seed an authorized collaborative test project from the existing sample through a documented test fixture, never change production authorization to make the demo pass.

## Review and handoff

Independent architecture review precedes code. Independent implementation review challenges privacy, native ownership/recovery, transactional authorization, lost specialized semantics, migration, accessibility and Watch overlap. Record finding IDs, disposition and regression evidence. Final handoff lists precise changes, migration/recovery commands, tests actually run, browser artefacts and remaining risks. No passing or complete labels until evidence exists.
