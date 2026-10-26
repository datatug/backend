# Shared cloud Watch coordinator

The cloud facade reuses `datatug-cli/pkg/watch` for scheduling, leases,
fencing, transitions, subscriptions, quotas and outbox storage. It reuses
`pkg/watchdaemon` for the user/runner protocol and notification transport.
`facade4datatug/watch_cloud.go` supplies current native account/project authority;
`watch_sources.go` intersects current source access with enrollment grants.
There is one state machine and one existing Core Check evaluator.

## Explicit project designation and identity

The canonical project is `spaces/<space>/ext/datatug/projects/<project>`.
First authorized manager enrollment atomically saves the environment's exact
`coordinationByEnvironment[environment] = {endpoint, namespace}` alongside its
runner grant. The trusted endpoint is
`https://api.sneat.cloud/v0/datatug/watch/<space>/<project>/<environment>`.
The existing public gateway already routes `/v0/datatug/` to DataTug Cloud.
The server never constructs this value from incoming Host/Forwarded headers or
an arbitrary manifest URL. Other environments retain their own entries.

Before enrollment, missing designation is a setup-needed state: users can save
Watches and managers can enroll a source-authorized runner. Present conflicting
metadata fails closed. Identity discovery returns the persisted descriptor;
Apps compares it with its fixed trusted API transport and never redirects a
Firebase token to project data. Summary and typed shared-project lifecycle
serializers preserve the map. Core's item-only shared project store cannot
replace this canonical parent; its legacy parent SaveProject uses another path.

Firebase verification identifies the actor; current native project/contact,
environment and source evidence is read in the same DALGO snapshot as protected
state. Enrollment tokens are returned once, scoped, expiring and revocable.
Only the issuer may rotate/reissue a credential; current project managers can
revoke it. A personal Watch requires an owner-issued runner. Explicitly shared
Watches can use other currently eligible runners. Registration means online
scope/capability status, not proof of source authorization.

Bot IDs have a persistent first-issuer/exact-scope reservation. Revocation,
expiration and offline status never release it because recipient links survive
credentials. This prevents another manager copying public bot metadata to
retrieve private deliveries. It is not bot-secret possession proof; first-ID
reservation squatting and automatic owner transfer remain unsupported.
Recipient connection still requires the short-lived private-chat nonce.

## Storage and wakeups

Physical Watch records remain under the server-only `detectiveProjects` subtree;
canonical project keys separately establish authority. `ext/datatug/watchChanges`,
`ext/datatug/watchScopes` and `ext/datatug/watchControl` are server-only extension
collections, never root collections. Global
account/channel quotas use the fixed deployment namespace across Spaces.
The borrowed DALGO Firestore client stays owned by the host.

Each definition/consent/retry/result mutation stages one bounded metadata event
inside its state transaction. Cloud Tasks is a wakeup layer: consumers reread
current Firestore state. Duplicate/reordered tasks are safe; one durable scope
registry coalesces future ticks. Periodic authenticated catchup repairs pending
and published-but-unconsumed work. Only terminal wakeup/change metadata events in `ext/datatug/watchChanges` receive
the seven-day TTL. Accepted Work events in `dt_watch_events` are distinct and
remain retained beyond runtime pruning. Accepted continuous results wake delivery immediately, without
waiting for the next evaluation interval.

Source edits revalidate bounded pages, persist continuation, block affected
Watches visibly and require review/reset. Claim, lease and completion authority
checks do not wait for a task. Missing projects terminalize their events; storage
outages retry rather than masquerading as missing/forbidden. The 4-candidate
fair claim cursor and bounded per-attempt admission graph avoid unbounded reads.
Existing runner maintenance and no-op transactions keep the authorization/gate
read set but avoid a shared gate write; all domain writes retain that fence.
Hosted polling is five seconds. These are explicit cost bounds, not measured
unlimited capacity or a high-availability claim.

Important regressions are `TestWatchQueueCoalescesEditsAndRejectsStaleTickAcknowledgement`,
`TestWatchQueueRecoversPublishedInitialEventWithoutConsumer`,
`TestWatchQueueDeletedProjectStopsTicksAndRetainsTerminalHistory`, the
`TestWatchCoordination*` lifecycle/rollback cases, the personal-runner and bot-issuer
privacy cases, and `TestFirestoreNoopAndRunnerCursorPreserveDomainFence` in CLI.
Queue source-change and result wakeup proofs remain separate from lease fencing.

## Existing shipping source execution

`watch_bundle.go` admits an immutable execution graph through current Check,
query and validator APIs. `WithClaim` keeps bundle disclosure in the same
lease/source/enrollment snapshot. The runner verifies the bundle digest and exact
bounded shipping SQLite artifact, then uses its owned temporary file through the
existing readonly query runner and Core Check evaluator. It never treats a bundle
URL as a local path or silently falls back to mutable local data.

Semantic identity pins source generation, schema, publication binding and fixture
provenance plus the Check/query/validator graph. Same-generation business rows,
configuration/business clocks, actor and acceptance timestamps do not reset the
Watch. They select a new exact evaluation artifact. Missing/corrupt/pruned
artifacts yield unknown/retry. Generation/source-definition changes require reset.

The supported local runner profile remains explicit local-owner/unrestricted
Check-asset mode with an operator-admitted SQLite alias; secured local Check-asset
policy sessions remain unsupported and fail closed. OVDB uses an exact approved
origin. This bridge does not create new monitored-source credentials. See the
CLI [shared cloud runner setup](https://github.com/datatug/datatug-cli/blob/main/docs/watch-daemon.md#shared-cloud-runner).

## Native acceptance fixture

`api4datatug/watch_native_integration_test.go` is opt-in, build-tagged integration
code. It requires explicitly owned loopback Auth and Firestore emulators and a
`demo-*` Firebase project. It uses a unique named backend database and refuses to
overwrite existing default-database discovery documents. Production uses the
host's existing physical default database; DALGO's logical `sneat` ID does not
create a physical named database.

The fixture uses actual Firebase sign-in/token verification, current native
owner/account rows, three independently enrolled Alice/Bob/Carol CLI OS processes,
real HTTP handlers, actual DALGO Firestore and a local SMTP receiver. Its controlled
native owner/contact adapter is a fixture boundary, not proof of the production
identity adapter; ordinary `host4datatug` and API tests cover that adapter and host
composition separately. No production user receives a message.

The fixture authors two explicitly test-only Checks/queries over the existing
governed Northwind 11045 shipping data at fixture commit
`38a51dda39d988f2d2bcf23703bd1a969d49f4a3`. Existing correction leaves the carrier
assignment absent; existing replay creates it. A second meaningful predicate is
healthy while blocked, fails when correction creates an actionable unassigned
backlog, then recovers after replay. This is carrier assignment, not physical
shipment. Both business transitions preserve semantic source identity.

The extended journey checks six SMTP transactions with six logical IDs, quiet
unchanged transitions, persisted private inbox/read state, one-shot lifecycle,
owner-only personal crash recovery, shared cross-owner failover, stale completion
rejection, wrong-environment/source denial, coordinator recreation and revocation.
The hold mode additionally exposes a private `ready.json` for Apps' actual-host
browser tool. Its one-use `subscriptionTimeoutFile` is fixture-only fault injection;
the normal journey never uses it. `sourceGitSHA` is the legacy CLI-source field;
`cliSourceGitSHA`, `backendSourceGitSHA` and binary SHA256 identify receipts explicitly.

Raw SMTP may repeat after ambiguous acceptance/crash; durable logical result/event
deduplication does not establish exactly-once external delivery. The acknowledged
normal path checks per-ID attempt counts as well as logical IDs. Sanitized sink
snapshots retain stable Message-ID and Watch link evidence without query results,
inputs, errors or credentials.

## Reproduce the automated journey

The pinned CLI module is built in its own module graph with
`GOBIN=<owned-private-bin> go install github.com/datatug/datatug-cli@<version>`;
`go list -m` supplies the backend's pinned version. Its downloaded `.info`
`Origin.Hash` supplies the full source commit. This needs authenticated read
access to private DataTug CLI/Core modules. CI uses its existing installation,
now restricted to those exact repositories, and removes the temporary credential
helper before running tests. It rejects extra/missing installations and proves
both repositories with authenticated Git access.

The following invocation was executed with owned loopback emulators on 2026-10-24.
The script's extended real-process journey passed in 136.61 seconds (Go package
138.421 seconds), with six actual SMTP acknowledgements, six distinct stable
Message-IDs and one provider attempt per ID. It preserves full failure output,
requires the named pass and rejects a skipped test. Backend CI runs it through
its existing locked Auth/Firestore emulator job, without browser hold mode.
The workflow's actual private-app access and Linux execution remain CI gates;
local synthetic credential tests are not proof of the live installation grant.

```sh
FIRESTORE_EMULATOR_HOST=127.0.0.1:18287 \
FIREBASE_AUTH_EMULATOR_HOST=127.0.0.1:18290 \
GCLOUD_PROJECT=demo-datatug-watch-cloud-gate \
DATATUG_WATCH_NATIVE_BINARY=/private/tmp/datatug-watch-cloud-native/module-bin/datatug-cli \
DATATUG_WATCH_NATIVE_SOURCE_SHA=0bfc8217927b6e38b128289d4118ef7a1556865a \
DATATUG_WATCH_NATIVE_OUTPUT=/private/tmp/datatug-watch-cloud-native/ci-script \
GOWORK=off wb run -- bash scripts/check-watch-cloud-native.sh
```

These addresses refer to explicitly owned test emulators, not production. Do not
reuse a port or erase emulator data owned by another task. The fixture generates
private enrollment tokens only in memory/child environments. It records
`receipt.json`, `smtp-accepted.json`, and test/runner logs in the selected private
directory; no token or monitored source secret belongs in shared artifacts.
The separate held journey passed for 900.11 seconds with both real browser cases.
It recorded zero spontaneous transaction deadlines and two deliberate one-use
subscription timeout injections. That is bounded concurrency evidence, not an HA
capacity promise. The acknowledged browser-created Watch also reached durable
email delivered state on its first attempt.
