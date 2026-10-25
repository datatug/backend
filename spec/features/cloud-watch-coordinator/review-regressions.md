# Cloud Watch review regression matrix

Implementation is in progress. This matrix identifies the exact review findings
and intended regression receipts; a test name here is not a passing-test claim.

| Finding | Regression | Current state |
| --- | --- | --- |
| Repeated edits fork recurring queues; stale acknowledgments overwrite urgency | `TestWatchQueueCoalescesEditsAndRejectsStaleTickAcknowledgement` | Written; awaits published CLI seam/typecheck |
| Published first event is lost without consumer/registry; outage TTL drops work | `TestWatchQueueRecoversPublishedInitialEventWithoutConsumer` | Written; awaits published CLI seam/typecheck |
| Hosted mutation routes omit singular daemon paths | `TestCloudWatchRealHostRegistersCompleteDaemonContract` | Written; awaits published CLI seam/typecheck |
| Accepted long-frequency result does not wake delivery promptly | `TestCloudWatchAcceptedResultWakesLongIntervalDelivery` | Pending |
| Project worker silently selects one environment | `TestCloudWatchReconcilesEveryEnvironment` | Pending |
| Revocation between lease validation and bundle read discloses bundle | `TestCloudWatchBundleSnapshotRevocationInterleaving` | Pending |
| Issuer retains manager role after losing an enrolled source | `TestCloudWatchCurrentSourceRevocationFencesRunner` | Pending |
| Concurrent distinct enrollments exceed active cap20 | `TestCloudWatchConcurrentEnrollmentCapacity` | Pending |
| Source edit leaves obsolete job loop or hidden failure | `TestCloudWatchSourceChangeBlocksUntilExplicitReset` | Pending |

Queue messages contain bounded routing metadata only. Source values, result rows,
subscription addresses, bearer tokens and monitored credentials are excluded.

## Checkpoint evidence

Focused backend tests passed with the published CLI pseudo-version ending
`27d74e0cb507`, including the admission budget/retry context, verified recipient,
paid-evidence outage and complete real-router registration cases. Real DALGO
Firestore emulator queue tests also passed under the race detector:

- `TestWatchQueueCoalescesEditsAndRejectsStaleTickAcknowledgement`
- `TestWatchQueueRecoversPublishedInitialEventWithoutConsumer`
- `TestWatchQueueDeletedProjectStopsTicksAndRetainsTerminalHistory` (tick plus
  query, Check, validator and query-validator events)

These component tests do not establish the three-process cloud Runner journey,
full facade authorization conformance or changed-code coverage. Those remain
required before completion.

## Deployed storage boundary

The landing owner's live readback verified the private-root denylist deployment
in [Firebase run 40076061186](https://github.com/sneat-co/sneat-firebase/actions/runs/40076061186).
Source and deployed rules SHA256 both equal
`a783c320bafc2c5c019ebb9d700c3f54751031be617fde4894f14571e25c0548`.
The exact-path direct SDK suite passed 273 tests. Existing project reads remain
covered; ordinary users cannot read/list/probe/write Watch state or queue roots.

The first composite-index deployment rejected redundant implicit document-ID
ordering. The forward repair removes those two composites and statically tests
same-order rejection while preserving opposite-order, collection-group, array
and vector configurations. The landing owner verified the original 23 required
composites ready, both TTL policies active, and actual REST query-shape probes.
The subsequent fair-cursor index is an additive follow-up. Emulator success alone
does not validate production index deployability.

This is storage-boundary evidence. Cloud Watch runtime/Scheduler/provider
activation and real recipient delivery have not been established by this receipt.
