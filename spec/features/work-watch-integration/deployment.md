# Deployment and data contracts

The hosted Work service reads `DATATUG_WORK_WATCH_CONFIG` once at construction.
It names a regular, mode-0600 JSON file, at most 1 MiB. Omit the variable when
the bridge is unavailable. Ordinary Work remains usable; Watch integration
fails closed with 503 when configuration is absent or invalid. Restart the
host after changing mappings or credentials. Never place this file, credential
values or storage connection strings in a project, Watch definition or browser.

Each `bindings` entry has `id`, `spaceId`, `projectId`, `endpoint`, `namespace`,
`coordinatorProject`, `environment`, `actors` and `checks`. Only one binding per
hosted Space/project is accepted. Endpoints require HTTPS, except loopback HTTP;
URL credentials, redirects, query strings and fragments are rejected. Requests
have a five-second timeout and a 1 MiB body cap. `actors` maps authenticated
Firebase UIDs to `{actorId, token}` credentials provisioned by the coordinator
operator. The bridge verifies the token's `/identity` response against the
configured principal and exact namespace/project/environment on every read.

Each Check mapping specifies exact `checkId`, `checkVersion`, `workCheckId`,
`scope: {environmentId, identityDomain}` and `inputs`. An input entry specifies
`name`, `type` and `subjectId`. Only explicitly allowed scalar values matching
the current authorized Work subject catalogue are copied. Unsupported, missing,
oversized and unmapped inputs are reported as omissions. The input allowlist is
also the administrator's safe-to-share value policy; do not map secret inputs.
Historical Check revisions need their own exact mappings. Never guess a subject
from its display label, alias or parameter name.

The existing project manifest contains only `coordination: {endpoint, namespace}`.
Hosted shared-project summaries now preserve and return that canonical field.
After installing the private server configuration, a current project assignment
manager activates its configured descriptor through the authenticated API:

```http
POST /v0/datatug/work/watch-coordination
Authorization: Bearer <current Firebase ID token>
Content-Type: application/json

{"spaceID":"the-space","projectID":"the-project"}
```

The body accepts only those two canonical scope fields; it rejects endpoints,
tokens, actor IDs and query parameters. A successful request returns
`{"configured":true}`. This bootstrap does not require an existing descriptor or
an online coordinator. The API invokes
`WorkService.PublishWatchCoordination(ctx, actor, space, project)`, which checks
current project assignment-manager/write rights in its DALGO transaction and
patches only the server-configured `coordination` field. Repeating activation is
safe. Viewers, ordinary contributors and outsiders cannot activate it. No secret
is returned or written to project metadata; unrelated fields remain intact.
Read the shared-project summary to verify the public endpoint/namespace. Both
remote-read admission and new handoff transactions then require that stored
descriptor to match the configured bridge. The integration browser host invokes
the same authority method for its synthetic owner. Existing native Git projects
continue to use their existing project manifest.

Deploy the additive CLI Event APIs first. Deploy the App's optional retained
`workContext` audit decoder before, or together with, the Backend capture change;
the previous strict App decoder rejects that new optional field. Enable the
Backend bridge only with the corresponding App. Back up coordinator SQLite and
hosted operational storage.
Coordinator events and Work receipts/evidence are durable; no historic event is
fabricated from older notifications. Existing Work IDs, Context sessions,
specialized Incident/Case records, schedules and assignments are preserved.
New hosted collections are `workWatchEvidence` and `workWatchReceipts`, under
the existing private project operational subtree. Keep direct client SDK reads
and writes denied, using the same operational-subtree policy as Work/Detective.
No distributed transaction or coordinator HA is introduced. Revert code and
restore coordinated backups for a full rollback; do not delete only receipts.

`GET /v0/datatug/work/watch-events` accepts `spaceID`, `projectID`, and optional
`watchId`. It returns authorized definitions with mapped `workCheckId` and current
observation, safe events, explicit context previews/omissions/sharing requirement,
canonical linked items, members, capabilities, current-user notifications and
address-free delivery status. Previews are not successful handoffs.

`POST /v0/datatug/work/watch-actions` accepts a strict body with project scope,
`operationId`, `watchId`, `action`, and `sharePersonal`. `create` additionally
requires `eventId` and a Work `draft`; `link` requires `eventId`, `itemId` and
`expectedVersion`; `sync` requires `itemId` and `expectedVersion`, and rejects an
`eventId`. Clients cannot supply evidence, mapped subjects, credentials or source
URLs. Every command returns canonical `WorkDetail`, including `watchEvidence`.
Incident creation is trigger-only; completed recovery events can create an
explicitly confirmed Case or Task. Existing-item linking adds a separate unapplied
bag; reconciliation adds evidence metadata without changing context or status.

Creation correlation is independent of actor/operation: trusted binding, exact
scope, Watch, event and work type identify one canonical create outcome. Each
explicit existing link can target another item. Exact operation/payload replay
uses local receipts before networking. Read-authorized correlated returns grant
no edit rights. Current project membership is always checked; archived targets
return 409. A recovered source, passing Check or closed linked work never stops
a recurring Watch or closes other Work automatically.

Five-record event pages are followed to completion with a maximum of 200 events
per view/sync. Work history and relationships each retain a 200-record bound;
aggregate pending writes are checked before commit. Larger history returns a
visible capacity failure. Unbounded coordinator Event retention grows storage;
operator retention/purge tooling and paged Work history beyond this bound remain
follow-ups. Imported Work evidence survives coordinator unavailability/deletion.

Assignment activity and My Work reuse existing Work behavior. Watches retain
their existing explicit subscriptions, in-app/email delivery and acknowledgement.
The bridge neither subscribes all project members nor adds Work reminder email.
An assignee who needs Watch email must subscribe with their own authorized
coordinator identity. Delivery status means queued/delivered to the configured
transport; the local test sink does not prove external mailbox delivery.

Retained Shipping execution consumes the investigator's exact currently applied
private entry. For Work-bound Incident/Case records, the capture transaction also
validates current canonical Work context, reciprocal native associations and
Case participation, recording immutable `workContext` IDs/versions in the audit.
Copied-source ancestry rejects an old private copy after its shared source head
changes. Legacy records retain their existing context validation. This additive
audit field needs no stored-data migration; its absence on older manifests is
preserved, including their original hashes.
