---
format: https://specscore.org/feature-specification
status: Implementing
---

# Work + Watch integration specification v1

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/work-watch-integration?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/work-watch-integration?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/work-watch-integration?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/work-watch-integration?op=request-change) |
**Status:** Implementing

Review checkpoint: reviewed v1, independent findings addressed below, 2026-10-24.
Owner: integration orchestrator. Scope: existing canonical Work and native Watch,
including the Northwind Shipping SQLite order 11045 journey. No postmortems,
replacement scheduler, event bus, or automatic incident policy.

## Index

| Feature | Description |
|---|---|
| [Evidence](evidence/README.md) | Captured acceptance evidence and its stated limits. |
| [Scripts](scripts/README.md) | Resettable acceptance launcher for the order 11045 journey. |

## Reconnaissance and gap matrix

Latest baselines: Backend 13be85f, Apps 10c9e457, CLI b1f5b8dd, Core 7a4377a.
Canonical repositories are clean. The enterprise-sso checkout has an unresolved
legacy ownership claim; it is outside this task and will not be modified.
This task uses isolated `datatug-work-watch` worktrees. Each repository has one
writer; other agents review without modifying that writer's files.

| Journey | Existing implementation | Missing wiring / owner | Risk / verification |
| --- | --- | --- | --- |
| Poll → trigger | CLI DALGO SQLite fenced leases, native Checks | durable channel-independent event / CLI | transactional event acceptance and restart tests |
| Trigger → notification | per-user inbox, durable delivery outbox/email sink | event identity in notifications / CLI | unchanged polls, retries, two runners |
| Event → accountable Work | hosted Work command receipts and roles | trusted bridge and cross-actor correlation / Backend | project access, atomic create/link/context tests |
| Work ↔ Watch | check/query Work links, standalone Watch page | Watch references, latest state/events and navigation / Apps+Backend | current auth and scope, browser reload |
| Incident → delegated Case | native Work delegation and snapshot inheritance | reuse Watch-origin context / Backend+Apps | Bob My Work, enrichment/proposals |
| Recovery → human resolution | Watch recovery; Work human closure | idempotent recovery evidence / Backend | no automatic close, archived item handling |

The running port-4200 application is an obsolete September build: Work/Watch
routes fail with NG04002. Acceptance must rebuild current source. Historical
Work and Watch reports are reconnaissance only, not new acceptance evidence.

## Journeys and UI

A shared-project member opens Watches or an in-app notification, selects a
meaningful event and inspects its environment, Check, native run receipt, time,
outcome and input context. Create Incident/Detective Case/Task opens the existing
Work draft editor with safe defaults and an explicit confirmation that selected
Watch context becomes project-shared. Link existing requires an editable item.
Submitting uses a stable event occurrence correlation, independent of UI retries
or actor-scoped operation IDs. Existing correlated work is returned/navigated to.
No work is created by polling, receiving a notification or acknowledging it.

The work page links the Watch and source Check, displays authorised current
Watch state and trigger/recovery history. The Watch page lists linked Work and
its investigation status. Assignment uses existing owner/assignee controls; a
lead delegates a snapshot-inheriting Case to Bob. Bob can enrich the child and
explicitly propose parent updates, create a private execution snapshot and run
authorised queries/Checks. Assignment grants no new source or project access.

Recovery is evidence. The Incident remains open until an authorised person
records its resolution. Recurring monitoring continues after closure; one-shot
Watches remain completed until an explicit reset. Reopening is human-driven.

## Domain contracts and correlation

The coordinator records immutable `Event` records in its existing DALGO store,
in the same accepted-completion transaction as observation/outbox updates.
`id` is stable over completion retry; fields include namespace/project/environment,
watchId, runId, definitionVersion, title, kind (`trigger` or `recovery`), previous
known value, outcome, occurredAt, Check identity/version, source fingerprint,
native checkRunRef, and bounded typed definition inputs. Event creation does
not depend on subscribers, delivery channels or notification cooldown. No event
is created for an unchanged condition, unknown evaluation or rejected stale run.
Each notification references its event ID. Acknowledgement only sets the
current user's read state; it changes neither Work status nor shared event.

Read APIs: coordinator `GET /v1/watch/events?watchId=…` and single event lookup,
with current definition visibility/scope checked server-side. Deleted/cancelled
definitions cannot authorise new Work handoffs. Events retain immutable source
inputs, never arbitrary runner credentials or raw source rows.

Hosted Work exposes authenticated Watch preview/list and an event-to-work
command. The request specifies Watch/event IDs, editable Work draft or target
item, operation ID and expected item version; evidence and context values are
never accepted from the client. The server fetches the event through a trusted
runtime-configured bridge, checks exact scope and explicitly mapped principal,
then transactionally writes Work, Context Bag, Watch/Check links, source snapshot,
activity and a project-wide occurrence/type correlation receipt. Linking may be
many-to-many. Distinct events after recovery are new occurrences; a repeated
delivery of the same event is a duplicate. Existing open work linked to the same
Watch is offered for reuse; new work requires deliberate user confirmation.

Coordinator and Work are separate databases: no distributed transaction is
claimed. Coordinator events are immutable; Work's local atomic receipt is the
handoff authority. Retrying after a lost response returns the committed Work.
No reverse coordinator write is required to establish a Work relationship;
backlinks are read from canonical Work rather than a second relationship store.

Recovery/trigger events can be imported into linked Work history through an
explicit refresh/reconciliation command. Import is idempotent by item+event ID,
does not change lifecycle, ignores stale ordering for current-state display and
retains event timestamps. Work details show freshness and offline errors.

## Context Bag and permissions

Watch inputs are snapshots, not a live mutable parent bag. Import only typed,
bounded values matched to the existing authorised Work environment's subject
catalogue, preserving exact environment/identity domain. Source provenance names
coordinator scope, Watch ID, event ID and native Check run. Omit unsupported or
sensitive inputs and explain omitted fields in preview. Never infer missing
scope from the first environment or copy raw matched rows into shared activity.
Native Check receipts remain references; matched-record investigation uses the
existing authorised read-only query/Check API. This slice does not invent a raw
row export contract. Personal Watch evidence requires explicit sharing consent
by its owner; another member cannot share it through assignment or guessed IDs.

Incident→Case uses existing immutable snapshot inheritance, explicit follow-parent
refresh and proposals. Child enrichment cannot overwrite parent values. Local
execution uses a private authorised snapshot; current project/source permissions
and read-only restrictions are checked again at execution time. Activity stores
IDs, outcome and timestamps, never Context Bag values or secrets.

The bridge is opt-in deployment configuration: trusted HTTPS endpoint (HTTP
loopback only for local test), fixed namespace/project/environment and explicit
Work actor → coordinator actor credential mapping. No request-supplied endpoint,
URL credential, redirect, arbitrary principal substitution or browser credential
storage. Credentials remain runtime-only; the project manifest retains only its
coordinator endpoint and namespace. Missing mappings fail closed. Current hosted
project membership is checked before contacting a coordinator and again inside
the write transaction. Watch visibility is checked by the coordinator for every
read. Clearing Firebase identity clears integration state.

## Notifications, runtime and failures

Reuse Watch subscriptions, in-app/email outbox, durable leases, delivery fences,
quotas, retries and email test sink. Personal recipients remain owner-only;
shared recipients must have subscriptions and authorised access. Do not add a
second notification system or silently subscribe all project members. Existing
Work activity makes assignments actionable in My Work; Watch delivery remains
the source-trigger notification. Email omits Context Bag values and raw rows.

At most one outcome is accepted per logical execution/fencing generation;
physical execution may repeat after a lease loss. Coordinator restart and runner
offline/reconnect preserve events, observations and delivery receipts. The same
daemon can run Coordinator+Runner roles; remote runners use the identical HTTP
protocol. SQLite storage remains single-coordinator, not an HA claim.

Offline coordinator: surface unavailable, retain committed Work evidence and
allow normal authorised Work activity. Lost handoff response: retry receipt.
Stale lease/out-of-order completion: existing fenced transaction rejects it.
Cancelled/deleted Watch: reject new handoff, retain historical Work snapshot.
Deleted/archived item: preserve links/history; reject new writes as existing
Work policy requires. Environment/project/principal mismatch: fail closed.
Partial Work create/context/link failure: transaction rolls back all writes.
Notification duplicates: existing recipient/channel/event outbox identity.

## UX, migration and observability

Use existing zoneless signals, Ionic divider card headers, labelled forms,
keyboard-accessible actions, busy/error states and stable deep links. Show
source, evidence and sharing scope before confirmation. Hide unavailable actions
only as a convenience; the API remains authoritative. No sensitive values in
URLs, analytics, email, audit summaries or browser persistence.

Migration is additive: a coordinator events table and eventId on new deliveries;
old notifications remain readable without pretending historical event capture.
Work adds source snapshots/correlation receipts and optional Watch projections.
No rewrite of existing Work IDs, native cases, Context Bag sessions or schedules.
Deployment notes document explicit bridge mappings, storage backup and native
runner access. Report event IDs, Work IDs, run/fence and delivery state for
diagnostics without printing credentials or private values.

## Acceptance and evidence

Run existing Work/Watch regressions and meaningful new tests for atomic handoff,
cross-actor duplicate creation, retry/out-of-order import, rollback, personal vs
shared access, viewer/outsider denial, project/environment/principal mismatch,
cancelled Watch, archived work and secrets exclusion. Reuse the native 11045
daemon script for combined and multiple runners, email sink and restart/reconnect.

The fresh browser journey must show a real accepted Watch trigger, in-app event
and verifiably queued/delivered test email; inspect/edit/confirm Incident;
Case/Task creation and existing linking; Bob assignment/My Work; inherited order
11045 context, child enrichment and parent isolation; native query/Check
evidence; recovery history without auto-close; deliberate human resolution and
continued recurring monitoring. Check one-shot completion/reset separately.
Save reset commands, exact commits/configuration, screenshots, test results and
console/network diagnostics. Label implemented, tested, partially tested and
untested outcomes separately. Independent spec and implementation reviews must
record high/critical findings, fixes and residual limitations before completion.

## Independent adversarial review decisions (before implementation)

Work reviewer H1: input names are not semantic identities. Accepted. Runtime
configuration must explicitly map exact coordinator scope, Check ID/version and
input name/type to a Work environment/identity-domain and subject. Revalidate
against the current admitted catalogue; no alias guessing. Unmapped inputs are
omitted, with an omission notice. The browser never supplies a semantic mapping.

Work reviewer H2: one-shot completion must not invalidate its event. Accepted.
Enabled and completed definitions allow handoff; paused/deleted definitions
deny new handoffs. Existing committed Work source history remains available.

Work reviewer H3: define distinct receipt identities. Accepted. Creation key is
hash(trusted bridge binding, full coordinator scope, Watch ID, event ID, Work
type), independent of actor/operation. The local receipt returns the existing
item after current membership/edit and lifecycle revalidation. Explicit links
use item+Watch+event identity and permit distinct target items; event imports
use item+event identity. Archived/deleted targets reject new mutations. Each
transaction rechecks current permissions even when replaying a receipt.

Watch reviewer H1: legacy one-shot delivery fallback can repeat without a
subscriber. Accepted. Derive canonical events strictly from initial/known
transitions before fallback notification logic. H2: recovery evidence must
ignore notification preferences/cooldown. Accepted: known false→true records
recovery even when recovery delivery is disabled; other matching transitions
record trigger. H3: event retention. Accepted: v1 events are durable and excluded
from bounded runtime pruning; operators back up coordinator storage. Explicit
retention/purge tooling is a documented follow-up, with storage growth disclosed.
H4: access race. Accepted: event/current-definition visibility reads share one
DALGO transaction, including list operations.

Both Work/UX reviewers require personal evidence consent in the command, not
just a modal. Accepted: a strict `sharePersonal` boolean bound to immutable
event ID and current mapped owner is mandatory for create, link and history
import that would disclose personal evidence. Persist consenting actor/event
provenance. Revalidate current definition version and event scope. Runtime
subject mappings are explicit safe-value allowlists, never name heuristics.

The UI clears previews, drafts and derived Work state synchronously on Firebase
UID/project changes and fences every asynchronous result/action with that
generation. Optional Watch projection failure must not break ordinary Work.
Bridge HTTP requests have a 5-second deadline, maximum 1 MiB response, no
redirects and fixed configured endpoints. Event reads are bounded and ordered
by occurredAt plus ID. Shared snapshot history survives source unavailability.

Transition table: initial matching observation with notify records trigger;
initial baseline records none. Unchanged known observations and unknown results
record none. Known false→true records recovery; other transitions that satisfy
the configured becomes_true/becomes_false/changes trigger record trigger.
Preserve last-known across transient unknown results. Source-reset starts a new
baseline. Meaningful one-shot matching trigger completes even without subscribers
or delivery, while recurring Watches continue. Existing delivery cooldown and
recovery preference affect delivery only. Event `previous` uses true/false/never;
`outcome` uses pass/fail. Current-definition access remains authoritative even
when an event snapshots historical owner/visibility.

Implementation review corrections: current definition visibility/lifecycle
authorizes new handoffs, while an older event retains its own pinned Check
version and allowlisted mapping. Reject future event versions; cosmetic current
definition changes do not invalidate historical recovery evidence. Personal
event snapshots additionally retain owner-only read and explicit sharing
consent even if the current Watch becomes shared.

An exact committed operation replay is recovered from local receipts before any
coordinator request, after current project read authorization and payload digest
validation. Correlated creation returns existing project-readable Work without
granting edit authority or copying new context. New link/sync mutations still
require current edit rights. Archived items retain the explicit 409 policy for
both new commands and exact replay; users can open their retained history by ID.
This deliberate UX limitation is recorded rather than called an execution loss.

Event reads follow five-event pages (each response at most 1 MiB) and reject
more than 200 events with a visible capacity failure, never silently truncate.
Imports atomically validate existing plus pending evidence and both references
against each 200-record bound. Linking an existing Incident requires its exact
environment to match. Linking adds mapped values in a separate, unapplied bag;
it never overwrites existing local context. Reconciliation imports safe event
metadata only, leaving all context and lifecycle choices with the user.

The browser acceptance review found a further existing integration gap: retained
Shipping Check execution validated legacy Incident/Case input maps even when
canonical Work owned their context. Work-bound captures now validate the current
canonical Work session, bag, entry and exact revision through Core WorkBinding
authorization in the same capture transaction. The actor's private applied
selection remains the execution authority. Immutable copy ancestry detects stale
copied heads, and unrelated enrichment does not invalidate an unchanged selected
entry. Optional `workContext` source coordinates augment the retained audit;
no legacy value map is hydrated and no shared bag is implicitly applied.

Completed one-shot recovery events allow user-confirmed Case/Task creation and
existing links. Incident creation remains trigger-only. This preserves the
canonical transition contract without losing the one-shot handoff entry point.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
