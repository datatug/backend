# Work + Watch integration: executed acceptance

Date: 2026-10-24. Delivered as local, committed implementation on
`datatug-work-watch` in Backend, Apps and CLI; not pushed, merged or deployed.
The [reviewed v1 specification](README.md), [deployment notes](deployment.md),
[resettable walkthrough](demo.md) and [launcher](scripts/launch.py) accompany it.

## Result and source provenance

The existing Northwind delayed-shipment order **11045** now crosses the real
Watch/notification → Incident → delegated Detective Case → authorised private
applied context → retained Check → recovery evidence → human closure boundary.
Checks, Queries and Watches remain artefacts, and no automatic work-creation
policy, new scheduler, event bus or parallel Work persistence was introduced.

The three isolated worktrees are under
`/home/ai/projects/.worktrees/datatug-work-watch/github.com/datatug/`.
Canonical checkouts and another agent's `enterprise-sso` worktree were untouched.
Latest relevant upstream changes were pulled before implementation.

| Repository | Implementation commits | Principal changes |
| --- | --- | --- |
| CLI | `5f6f0776e2ff7e4bde5b5822db255e6fa9e566b4` | Transactional fenced, durable, permission-checked events and notification references; one-shot/event semantics |
| Backend | `9960cf6`, `0819e6b`, `d4c6eff`, `165ea87`, `bd806c2`, `e33e660` | Reviewed specification; trusted bridge and atomic correlated handoff; canonical Work context validation for retained Shipping execution; test-host optional-port preservation; failure-edge tests; authenticated coordinator activation |
| Apps | `ff367e6f`, `df37e8d9`, `4639c25e`, `b007639b`, `28bda2ca`, `9e8290df`, `4ff1abd9` | Shared Watch routes, handoff/reconciliation/navigation, private retained manifest codec, real-service browser coverage, Ionic interactions, responsive controls and shared manifest projection |

No Core or demo-project source changes were needed. The demo launcher reuses the
existing `watch-shipping-demo.py` preparation and the hosted Shipping mutation API.
Its test-only adapter materializes exact accepted SQLite revisions for native
runners; it does not introduce a production replication service.

Accepted runtime binaries were built from clean committed source:

- CLI revision `5f6f0776`, SHA-256
  `a215e11287db2a0803eb42eb39bf93319323166ff1977bf947513fbc52045be2`;
  embedded build information verifies `vcs.modified=false`, CGO enabled.
- Backend integration host revision `165ea87`, SHA-256
  `fa8028aa26baaa579e158434d3f22186e1fab3bd2f1107621dc87c97bc39f4be`.
  Go test binaries omit VCS metadata; the build log and clean source receipt
  establish provenance separately.

The later `e33e660` administrative activation handler was independently reviewed
and exercised through actual Firestore-backed registered HTTP routes: manager
activation succeeds twice from an absent descriptor, while contributor/viewer/
outsider attempts leave metadata unchanged. Six handler/route tests pass in
`evidence/backend-watch-coordination-tests.txt`. It was added after the accepted
main browser runtime; that runtime's Backend binary remains explicitly pinned to
`165ea87`, rather than being relabelled as the later revision.
The complete `e33e660` integration host also compiles from a pristine Git archive;
its binary SHA-256 is
`0a590e8a164a155093c80229e15763045a905dd2a2a9d3e3da3ff88a10e8c380`.
See `evidence/backend-admin-build-receipt.json`; it was not silently swapped into
the accepted running fixture.

The full three-test browser lane ran source UI `ff367e6f` plus committed E2E
corrections through `28bda2ca`. The subsequent independently discovered Watch
layout fix is `9e8290df`; the shared Firestore metadata descriptor fix is
`4ff1abd9`, independently reviewed with 38 additional service tests passing.
Both were rebuilt with matching metadata and checked again interactively.
The data journey was not reset merely to validate these controls.

## Acceptance coverage

| Criterion | Executed evidence / outcome |
| --- | --- |
| 1. Existing Work/Watch regressions | Backend Work/Shipping suites, CLI Watch/daemon normal and race suites, 120 focused UI tests, 38 shared metadata/service tests, 595 address tests pass. This is relevant regression coverage, not a claim that every repository test or remote CI ran. |
| 2–5. Event, email, Incident/Case/Task | Real Chromium lane passes all three tests. Trigger source/environment/native run shown; Alice confirms an edited Incident, independently creates Case/Task, and links existing work. Five actual email test-sink files correspond to four shared trigger/recovery deliveries plus one personal one-shot delivery. No external SMTP delivery is claimed. |
| 6–7. Delegation and Context Bag | Alice owns the Incident and delegates Bob's Case with due date; Bob sees My Work. Snapshot inheritance, independent enrichment, explicit proposal/acceptance and private execution copy/Apply are verified. |
| 8. Authorised investigation | Real retained Check consumes Bob's exact private applied order selection, with two canonical Work provenance references; wrong scope/outsider/stale canonical source cases have backend regressions. Queries/Checks/Watches retain exact configured environment/domain. |
| 9–10. Deduplication and fencing | Many real evaluations across three runners produce one trigger and one recovery for the shared Watch. Cross-actor concurrent Firestore creation returns one Work ID. CLI transaction/race suites reject stale fences and duplicate completion/delivery. Exactly-once physical execution is not claimed. |
| 11. Restart and offline/reconnect | Final runtime's operational receipt records the actual remote-runner TTL expiry, reconnection, coordinator process restart, fresh registrations/evaluation and comparison of durable identities/read state. See the operational evidence section. |
| 12. Backend visibility and scope | Live privacy probes reject another user's personal list/guessed event, runner event read, substituted scope and hosted nonmember read. Unit/HTTP suites cover personal historical promotion, mapping/scope/role boundaries and strict request envelopes. |
| 13–14. Recovery and monitoring | Browser imports recovery while Incident remains open, then explicitly resolves/closes it. Recurring Watch remains enabled. Independent browser follow-up moves the personal one-shot's linked Task through In-progress→Done; the Watch remains completed with unchanged event IDs, email hashes and source. Deliberate rearm is unit tested and its real accessible control is visible/enabled, inspected without activating it. |
| 15–16. Browser and repeatability | Three real-service Chromium tests pass together from clean disposable state. Reset instructions and owned-service launcher are versioned. Independent cold reload/mobile/acknowledgement results are retained separately. |
| 17. Audit | Work links, assignment, lifecycle, Watch trigger/recovery and retained immutable Work/context references are present. Safe metadata only is stored in activity/email; unmapped sensitive inputs are omitted and covered by tests. |
| 18. Failure/adversarial cases | Backend receipt/reconciliation tests cover reordered/duplicate evidence, exact offline replay, changed-payload conflict, cancelled/deleted source, archived/deleted target, permissions and atomic rollback. CLI tests cover stale leases, visibility races, history promotion and duplicate delivery. |

## Browser and retained evidence

`evidence/browser-full.txt` is the actual Nx/Playwright result: **3 passed**,
including the main journey, independent Work/context/stale-write/viewer-denial
journey, and all-type/existing-link/personal-consent/cross-actor correlation
journey. No Work, Watch, Context Bag, Check or SQL request was mocked or
intercepted. The external-service guard recorded zero escaped or live DemoDB/
GitHub requests. Actual local Auth/Firestore, Backend and native daemons executed.

Primary canonical IDs retained in the accepted fixture:

- Incident `w-1114471d70bbcf0176804ec834dddfaa`
- Detective Case `w-c4be99a1f3d13881403fe7c13280705e`
- Remediation Task `w-abb06371ae7f0ce5c83118c99a527e94`

The shared Watch has exactly two immutable events: trigger
`3c522c4a541c4052501d258169cd8b30a339acccf7fc7e05b5dec76b007ec57b`
and recovery
`a0aed7d3fb90efd9bf6e6402d476f1595a15914e1c66b99b4b6dfb4098c90779`.
The personal one-shot has one recovery event and is completed.
Its linked Task `w-2f867460369188e7305b2ccb451bd6d5` was deliberately completed
by a human in the independent browser follow-up, without rearming monitoring.
The hosted source moved only through authorised `correct` then order `replay`,
from revision 1 to revision 3; accepted/native byte hashes match. The final
source SHA is `cb5417ef0d9a2d192e84c8295d025315c999c368bbe53e73d195d4be46be316e`.

The native carrier-assignment Check and hosted receipt investigation Check are
different artefacts. The UI says **Investigation Check** for the configured
mapping; evidence preserves the original native Check/version/run reference.
Receipt success alone is not presented as carrier recovery: the subsequent
native recovery event establishes the monitoring evidence.

Primary browser diagnostics contain no blocking Work/Watch errors or page
exceptions. Existing ancillary checkout-configuration CORS, optional localhost
agent discovery refusal, optional GitHub Business Query activity-context 503,
and navigation cancellations are retained in diagnostics;
this report does not claim a completely silent browser console/network.
The browser executed the retained Check with applied Work context. Query
navigation/backlinks were exercised; Query context consumption is covered by
existing facade tests, not claimed as a successful browser Query execution.
The Backend fixture freezes its audit clock while native events use wall clock;
these timestamps do not measure end-to-end latency.

The independent final browser pass on `4ff1abd9` has no page exceptions or HTTP
errors. It cold-loads retained Work/Watch evidence, follows the mapped Check,
checks Bob's My Work and immutable manifest, verifies the 390px layout and an
actual mobile tap, and connects the existing Coordinator controls. Exactly one
real inbox acknowledgement returned 200 and changed its read receipt; the
credential field disappeared and the credential was absent from browser
storage. The emulator-only fixed warning can overlap the bottom of the mobile
control label, but its actual tap target is unobstructed; this low visual issue
does not occur in the production profile without that warning.

## Independent reviews and corrections

Independent reviewers challenged the specification before significant code.
Their findings are recorded in the specification and
[implementation review](implementation-review.md),
[canonical-context review](canonical-context-review.md) and
[UI/contract/browser review](ui-independent-review.md).
CLI review is versioned in its `docs/architecture/work-watch-review.md`.
The later production-bootstrap API has a separate
[activation review](coordination-activation-review.md).

Important fixed findings: semantic subject mapping must be explicit; historical
personal events stay private after promotion; create correlation must span
actors; source/create/context/link writes must roll back together; Work context
must actually reach retained execution; shared routes must admit Watch deep
links; test adapters must preserve optional native ports; copied private
selections must reject replaced canonical heads; and responsive monitoring
controls must remain reachable. The shared Firestore metadata projection now
preserves the public coordinator descriptor, allowing existing direct controls
to connect instead of falsely reporting an unconfigured coordinator.
Failed diagnostic attempts were used to fix
these problems and are not represented as successful acceptance runs.

No reviewed critical/high issue remains open. The independent browser reviewer
also checks acknowledgement and live process recovery rather than relying on
implementer summaries.

## Operational evidence

The accepted private runtime directory is
`/tmp/datatug-work-watch-final-green-vnrqxsvv/run`.
It owns loopback Auth/Firestore/Backend, one combined Coordinator/Runner and two
outbound Runners; it does not require each shared-Watch user to operate a daemon.
Private credentials/configuration and emulator exports are excluded from Git.
Safe live, privacy, independent-browser and recovery receipts are retained under
`evidence/`. The earlier native regression receipt is explicitly labelled with
its earlier binary SHA; final-runtime receipts use the exact committed binary
above and are the authoritative integrated result.

The final [operational receipt](evidence/runtime-recovery-proof.json) is **PASS**
(09:39:09–09:40:44 UTC). Runner 2 actually stopped, expired under the existing
90-second liveness TTL while Runners 1/3 continued monitoring, and reconnected
with a new PID. The combined Coordinator/Runner then restarted with another
PID; all three registered freshly and a new recurring evaluation completed.
Before/after snapshots are identical for eight Work items, all event IDs,
notification read state, delivery state/attempts, five email hashes and the
accepted source revision/hash. The completed one-shot's last run did not change.
The orchestrator independently parsed the receipt and compared the snapshots.

The owned runtime and static preview were left running for local inspection:
`http://127.0.0.1:4201/space/space/store/firestore/project/project/watch/order-11045-shared`.
Use the disposable fixture sign-in from the walkthrough. This is an already
recovered demo; repeat the initial-trigger lane only after the documented reset.

## Deployment, limitations and untested areas

Deploy the updated Apps decoder before, or together with, Backend producing the
optional retained `workContext` field. Existing retained manifests remain valid;
no Work/context value migration is required. Back up the coordinator database
before applying its additive event schema. Keep bridge and coordinator storage
credentials outside project-visible manifests. The manifest contains endpoint
and namespace only. See [deployment details](deployment.md).

Remaining medium/low limits are explicit: one configured bridge binding per
hosted project/environment; at most 20 Watch definitions and 200 events/imported
evidence entries with visible capacity failure; allowlisted scalar context only,
with raw matched rows investigated through authorised source APIs; durable event
growth without retention/purge tooling; runner-local native receipts referenced
instead of exported; trusted hosted inbox read-only, acknowledgement through
existing connected Coordinator controls. SQLite is single-coordinator, not HA.

The native fixture explicitly opts its copied synthetic project into existing
`local-watch-owner` source admission. General secured/private project-asset
runner grants remain fail-closed as documented in CLI `docs/watch-daemon.md`;
this test is not evidence of a general hosted/private runner-policy integration.

External email delivery, production deployment, coordinator HA, arbitrary
third-party database providers, remote CI and an exhaustive all-repository test
run were not performed. These are not inferred from local tests. No push/merge
or production mutation was performed. The implementation, focused unit/race/
integration tests, real-service browser journey and documented reset are local
deliverables; publishing remains a separate action.
