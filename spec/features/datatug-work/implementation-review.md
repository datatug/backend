# Implementation review — version 1

Date: 2026-10-23–24. Reviewers: independent architecture/security agent; orchestrator reviewing that agent's native changes; independent frontend inspection and browser evidence review. This log records findings and fixes; final acceptance evidence belongs in `delivery.md`.

| Finding | Resolution / regression |
|---|---|
| Generic native Incident mutations could diverge from canonical Work | Native shared lifecycle Append rejects; verified resolve stages canonical record/activity with native proof/events. `TestWorkNativeResolveAtomicCanonicalStateAndReplay` exercises rollback and retry. |
| Native Case mutations could bypass Work participation | Case actions and accepted-run admission check current Work participant/manager and migration gate. `TestWorkNativeCaseEvidenceRequiresParticipant`. |
| Reopen could reuse an old resolution | Explicit versioned reopen event, cleared current resolution, epoch and run freshness checked before and during finalization. `TestWorkNativeResolveAfterReopenRequiresFreshRun`. Historical event versions remain unchanged. |
| Machine proof silently accepted arbitrary manual closure criteria | Native request now includes explicit `criteriaAccepted` and client-observed `expectedWorkVersion`, both digest-bound. A changed criterion requires fresh review. `c4481ce`. |
| Case and Incident relationship views could drift or resurrect unlinked edges | Native Case view derives canonical Incident relationships; old unmarked references remain historical. `TestWorkCaseRelationshipProjectionDoesNotResurrectDeletedLink`. |
| Project-wide activity/link scans silently truncated history | Per-item indexed live edges/proposals; immutable nested activity with actor-bound pagination. `TestWorkFirestoreGraphIntegrityAndActivityPagination` writes across page boundary and checks no gaps. |
| Concurrent additions could exceed readable project/link capacity | Transactional capacity reservation and graph-generation fence; migration reserves its complete import up front. Directed blocks cycle checks and parent depth32 enforced. |
| Stale proposals permanently consumed capacity | Explicit proposer cancel / target-owner reject, no context-value read required; live indexes removed while original proposal and audit remain. `TestWorkFirestoreStaleProposalDismissalSurvivesSourceRevocation`. |
| Source access loss hid accountability metadata | Metadata reads and ordinary edits survive source loss; Context reads/copy/apply still enforce current scope. Same stale-proposal regression verifies this boundary. |
| Work mutations omitted existing current paid-service admission | Work Action and migration use `verifyQueryProjectWriteService` in their commit transaction; native fixture now supplies actual Personal Space, Paymentus owner and plan documents. No production exemption. |
| Work catalog captured pre-adapter source resolver | Composed session options rebuild Work when native/Shipping resolvers change. Final catalog preserves exact environment + identity domain. |
| Private execution receipt lost its session ID on retry | Receipt persists and restores private execution session identity. |
| Work source mount could differ from project transaction owner | Constructor enforces existing `sameNativePort` identity check. |
| HTTP activity index used an unsupported descending document-key scan | Reverse numeric version keys with ascending scan; actual Firestore emulator regressions passed. |
| Shared navigation rejected `/work` before reaching its routes | Address validator and Ionic parent route guard updated with route regressions. |
| Ionic route proxy supplied empty live ancestor path | Scope resolution includes the current inherited route snapshot; regression and actual browser navigation. |
| Context command generated two different idempotency IDs | Frontend sends the native command ID as outer Work operation ID; wire regression required before final browser acceptance. |
| Modal drafts survived principal/scope changes | Independent reviewer requested synchronous modal closure and draft scrubbing; final regression recorded by frontend lane. |
| Mobile accountability was below a tall empty Context Bag | Accountability/delegation moved ahead of context at narrow widths; opaque IDs moved out of primary UI; stable desktop and390px captures independently reviewed and passed. |

| Corrupt JSON null extension could panic on hydration | Reject null maps in hydration and metadata stripping; corruption regression in `work_specialized_edges_test.go`. |
| Empty-role or foreign-space contacts appeared in assignment directory | Member enumeration now uses the same project-scope/nonempty-role boundary as project authorization; `TestWorkAssignmentDirectoryExcludesUnassignedAndForeignContacts`. |
| Empty local default set hid delegated inherited values | Initial selection prefers populated inherited set; explicit local selection remains available; component and real browser regression. |

| Relationship activity did not identify the exact changed edge | Immutable child creation now records parent/inheritance/link ID; link/unlink events record stable edge ID. `TestWorkAuditIdentifiesDelegationAndExactChangedRelationship`. No bilateral parent version bump is required: child audit plus the single authoritative edge identifies delegation without invalidating unrelated parent edits. |

| Active Incident transitions could carry a misleading resolved outcome in audit | Model rejects outcomes on active transitions; UI sends outcomes only for resolution/watching/closure. `TestWorkActiveIncidentTransitionCannotClaimResolutionOutcome`; final UI regression required. |
| Failed modal mutations hid retry/conflict controls behind a disabled overlay | Frontend closes failed overlay to focused recovery while preserving immutable pending command/drafts; final component/browser regression required. |

## Independent checkpoint

At backend `feec876` (native/API boundary regressions `bce09a7`), independent review found no remaining blocking architecture/security finding in Work API/context/graph/audit/native bridging or frontend identity cleanup. Root independently approved reviewer-authored native integration and the narrow unreachable-guard simplifications. Stable Incident desktop/390px and inherited Case Context Bag390px captures passed visual review. Complete final browser journey, form/status captures and final CI gates remain separate acceptance evidence.

## Watch boundary

Core PR [409](https://github.com/datatug/datatug-core/pull/409) merged. WB updated Work PR [410](https://github.com/datatug/datatug-core/pull/410) to combined commit `a3b525b277718f5c2e488b5756c4fc9e037011bd`, with main parent `d3579d7c6a1d2280f3fd9b3a7a618857fd3070fc`. Core domain, Context Bag, project schema and DALGO/file storage tests passed against that combined commit. No Watch scheduler, runner, coordinator, lease or delivery code was edited. The exact published Watch CLI PR [473](https://github.com/datatug/datatug-cli/pull/473), `be05d87a4805ff3465150839a97cd3dd95e73f18`, subsequently passed the unchanged native order11045 script against that combined Core: three real runners, seven local email-sink deliveries, durable coordinator restart, and all owned processes stopped. [Evidence](evidence/watch-2026-10-24/README.md) records commands, package results and the host umask correction. Watch browser UI was not rerun. Final Core `c14594e4f0b4f5b07753f4ec15f81067851b4e52` adds tests and an independently reviewed unreachable-guard simplification; PR410 checks passed (three pass/four skipped).

## Retained implementation boundaries

Hosted Firestore operational storage is supported. Local/unregistered Git Work remains unavailable. Current list profile bounds a project to5000 Work items and200 live relationships per item, with100 pending context proposals per item and paged immutable activity. Checks and Queries can be references; unsupported Watch/dashboard target resolution fails closed until the owning integration exposes a verified lookup. No scheduler, notification delivery, Postmortem routes or AI workflow was added.
