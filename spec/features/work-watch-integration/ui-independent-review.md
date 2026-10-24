# Independent Work + Watch UI and contract review

Reviewer: `ui_scout`, independent of the Apps/Backend implementers. Date: 2026-10-24.
Disposition: no unresolved critical/high findings in the reviewed source. The full three-scenario browser job and subsequent independent browser pass succeeded. The actual post-restart receipt was independently read and verified; runtime recovery passed.

## Review scope and evidence

Inspected the actual Apps sources, existing Work/Watch browser profiles, Backend integration contracts, and live baseline in Chromium. The initial port-4200 build was obsolete and its Work/Watch deep links raised NG04002. A later fresh integrated browser attempt separately exposed missing shared-project Watch route/address admission. Historical reports and implementer summaries were not counted as new browser evidence.

The reviewer owns temporary runtime/browser tooling only. Source changes were made by the accountable repository writers. Independent review comments covered project identity, user switching, context scope, event provenance, privacy consent, work correlation, source navigation, offline state, accessibility and monitoring controls.

## Findings and resolutions

| Severity | Finding | Resolution verified in source |
| --- | --- | --- |
| High | Hosted Work and direct Coordinator sessions had different authority boundaries; a retained credential or stale async result could cross a Firebase user/project switch. | Trusted Work operations use authenticated server mapping. The direct session binds to the application principal; WatchPage clears credentials/view state on principal change. WorkWatch clears previews/drafts synchronously, cancels reads, and checks actor/project/Watch identity before applying mutation results or navigating. |
| High | Generic Watch routes existed but shared-project route/address registries rejected actual deep links. | Shared Watch list/detail/new paths were admitted through both routing and address layers, with route/address regressions. The issue was discovered in the actual browser, not inferred from generic route declarations. |
| High | Replacing hosted Watch details with the trusted panel hid existing monitoring, subscription and acknowledgement controls. | Existing direct Coordinator controls remain reachable behind an explicit advanced connection. The trusted path does not require every user to operate a local daemon. |
| High | Watch host block layout gave the scrolling content the full viewport height below its header; bottom monitoring controls were unreachable. | Reused the existing Work flex-column/full-height convention and constrained/wrapped the control. Actual desktop click and mobile hit-target/tap were verified after rebuild. |
| High | Shared Firestore summary mapping dropped the credential-free Coordinator descriptor, so advanced controls incorrectly showed no Coordinator. | Preserved only the explicitly validated endpoint/namespace fields, with focused metadata regressions. Real direct connection and notification acknowledgement subsequently passed. |
| High | Personal sharing checks based only on a Watch's current visibility missed historical personal events after promotion to shared. | The server supplies per-event `requiresSharing`; create/link use the selected event's flag and whole-history reconciliation aggregates all required consent. The API remains authoritative. |
| Medium | Work-detail linking inferred `sync` merely from the presence of the current item. | Explicit `reviewMode` distinguishes normal link from history reconciliation; sync omits eventId and reconciles bounded history. |
| Medium | The native source Check and mapped hosted investigation Check had different identities and meanings. | `workCheckId` drives hosted navigation; when different, the link says **Investigation Check**. Native Check identity/run reference remain in evidence. A passing receipt Check is not described as proof that carrier assignment recovered. |
| Medium | Work draft environment selection could fall back to another domain sharing the environment ID. | The draft exposes only the exact trusted preview environment/domain and validates both before dispatch. Context values are fetched by the server, not accepted in the handoff request. |
| Medium | Existing-link candidates stopped at the first Work page; offline refresh discarded useful evidence. | Candidate reads paginate; prior evidence is retained with a stale/freshness indication while offline and cleared on permission loss. |
| Medium | Completed one-shot Watches had no deliberate rearming action. | `Monitor next occurrence` uses the existing lifecycle API, preserving the last known result and historical occurrence. It is distinct from source-baseline reset and does not silently notify again for an unchanged condition. |
| High (test host) | The accepted-SQLite materializer embedded a minimal interface, hiding optional context-scope and retained-evidence methods; the real applied-context flow returned 503. | The fixture now embeds the concrete service, asserts its optional ports, and runs an actual HTTP regression covering context-scope, retained guards and Bob's exact copied private Session. Production source APIs were preserved. |
| Medium | Review forms appeared below the activated control without a focus/scroll transition; a screenshot helper reset mobile scroll. | Review heading receives focus/scroll, and the mobile handoff screenshot retains the reviewed form position. Long evidence identifiers are wrapped. |

Spec review also required separate event/type create correlation and event/item link receipts, backend-enforced personal sharing consent, explicit omitted-context explanations, and defined handling of archived/deleted correlated work. These decisions were recorded by the orchestrator and Backend reviewer; this UI report does not independently claim every Backend failure test.

## Retained canonical Work provenance contract

The optional `workContext[]` manifest extension was independently inspected. It carries only immutable identifiers and positive safe-integer versions for at most two canonical Work selections; unknown fields, embedded values, empty/padded identities, invalid versions and duplicate Work IDs are rejected. Older manifests remain readable by omitting the field.

Existing actor, active private session, native database/project, exact applied Bag/entry revision, input and source-pin checks still execute. The new references grant no authority and must not cause automatic shared-Bag retrieval or actor substitution. The private applied revision remains the execution input authority. The Backend helper inspects current canonical Work, participant/source scope and matching current heads within capture transactions rather than hydrating legacy value maps.

Older deployed strict codecs reject the new manifest key. Deploy updated Apps first or coordinate Apps/Backend rollout. No value-store duplication or data rewrite is required.

## Validation inspected directly

The reviewer read the actual result logs: project-address regressions **595 passed**; focused Watch/rearm tests **23 passed**; retained-contract tests **25 passed**. These are distinct suites and are not presented as a complete application regression count. Fresh builds and final integrated browser tests are owned by the root verification record.

The temporary versioned launcher was actually executed: clean Auth/Firestore, real Backend, combined Coordinator/Runner plus two remote Runners, exact accepted hosted SQLite bytes, one shared recurring Watch and one personal one-shot baseline. A read-only probe captured **66 completed evaluations for each Watch across all three Runner IDs**, with exactly one shared trigger, no one-shot trigger, and two email test-sink files. This proves actual execution and unchanged-poll suppression; it does not imply exactly-once physical execution or external email delivery.

A subsequent browser attempt exposed the materializer's optional-port 503 and an unrelated graceful runtime SIGTERM. The signal sender/cause was not conclusively identified. Logs, exit receipts and the complete export were preserved; the next runtime uses an explicit detached process session and PID ownership. This infrastructure observation is not claimed as the cause of the API 503.

The earlier browser failure at recovery used plural `/shipping/actions`; the production endpoint is singular `/shipping/action`. The reviewer acknowledged the suggested-test mistake and independently verified a real singular `correct` call returned 200, applied revision 2, and materialized exact accepted bytes. No replay occurred in that diagnostic runtime. Its failed-run evidence was preserved before a new clean runtime was launched.

## Remaining medium limitations

- The trusted hosted notification list remains read-only. The actual direct Coordinator UI acknowledgement path passed, including a real read receipt and durable read state after restart; no credential was recorded.
- Reconciliation history is deliberately bounded. A capacity refusal must remain explicit; no truncated import is represented as complete history.
- The fixture freezes Backend business/action time while native Coordinator timestamps use wall clock. Screenshot timestamps are not a measured end-to-end latency trace.

An independent interactive probe after the optional-port fix verified real Bob Sessions HTTP 200, the exact private execution Session in Angular state (`loaded=true`, `busy=false`, no error), and its actual Ionic option `.value`. Ionic had moved the host `aria-label` into its shadow content and did not reflect dynamic option values as attributes. The failing E2E selector therefore matched zero hosts despite correctly loaded data. Tests now select the stable `label` host attribute and inspect option properties; no unnecessary product state change was introduced. DOM/state/network facts and a screenshot were preserved.

## Final independent browser observations

Read the root's actual combined-job log: **3 passed in 1.2 minutes**, with zero live/escaped DemoDB or GitHub requests. The functional job used the committed implementation and final test selectors; later layout and metadata fixes were separately rebuilt, stamped and verified through focused tests and the independent browser.

The independent Chromium pass used the actual latest UI build `4ff1abd9`, real Firebase Auth/Firestore, real Backend and native Coordinator. It captured nine screenshots and verified:

- Cold Watch trigger/recovery, mapped Investigation Check navigation, retained Closed Incident, and narrow-layout bounds.
- Bob's actual assigned Case in My Work and its inherited context.
- The actual retained Check run: actor Bob, Bob-owned private execution Session, exactly two canonical Incident/Case references, and the selected order matching the scenario. The report stores identifiers/versions and a match boolean, without raw Context Bag values.
- Direct Coordinator connection through the UI. The credential field disappeared after connection and the credential was absent from local/session storage. No credential was included in screenshots, traces or reports.
- Exactly one native notification acknowledgement: real read endpoint returned 200 and exactly one previously unread ID acquired read state.
- Completed one-shot monitoring remained visible. The enabled **Monitor next occurrence** action was inspected by its accessible name and geometry, and was not clicked.
- An additional authorised human flow moved the personal one-shot's linked follow-up Task through In-progress to Done. Its Watch remained completed; event IDs, definition version and all email-sink file hashes were unchanged.

There were zero JavaScript page errors and zero HTTP error responses in the independent pass. Optional external checkout CORS and optional local-agent discovery failures are retained/classified in the diagnostic report; this is not a claim that every network request succeeded.

On mobile, the fixed emulator-only warning visually overlaps the control label tail. The actual centre hit target was the intended button and a normal, unforced tap succeeded. This remains a low fixture-overlay presentation limitation; the report does not claim the screenshot had no clipping.

Read-only live privacy probes separately verified native personal event/list denial to Bob (404), Runner-token denial on user events (401), explicit scope-substitution denial (403), and nonmember denial on the known hosted project (403). A guessed unconfigured project returned 503 without data; that was preserved as an availability observation and was not counted as permission proof.

Actual report files are in the active runtime: `independent-browser/report.json`, `one-shot-closure-proof.json`, `live-privacy-proof.json`, their screenshots, and the separately recorded runtime recovery proof. The recovery receipt passed and was independently inspected: the remote Runner process stopped at 09:39:10 UTC, its existing 90-second liveness expired, and the two remaining Runners continued evaluations. A new remote Runner PID reconnected. The combined Coordinator/Runner then restarted onto the same SQLite store, all three Runners registered freshly, and a new recurring evaluation completed. The completed one-shot did not execute again. At 09:40:44 UTC, before/after durable state was exactly equal: eight Work records (hash), five email-sink files (hashes), definition versions/lifecycles, two shared and one personal event, in-app notification IDs and acknowledged read state, delivery states/attempts, and accepted source revision 3/SHA. No Work or source mutation occurred during these controls. This is an actual process restart/offline proof, not an inference from tests or agent summaries; exactly-once physical execution is not claimed.
