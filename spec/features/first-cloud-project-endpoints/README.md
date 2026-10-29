---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: First cloud project endpoints

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=request-change) |
**Status:** Draft
**Source Ideas:** —

**Used by:** [`first-cloud-project-journey`](https://github.com/datatug/datatug-apps/tree/main/spec/features/first-cloud-project-journey) in `datatug/datatug-apps`. That spec holds the user journey, the good result of each stage and the whole-journey end-to-end test. This one holds the server contract.

## Summary

Backend endpoints for the first DataTug Cloud project journey: create a project in a new dedicated Space in one call, add DemoDB.dev database connections to it, serve its own connection catalog, invite and admit collaborators under the founder's sharing rules, and read who has access.

## Problem

The founder's decisions (2026-10-29, verbatim):

- On Spaces: "create a dedicated project space by default" and "Existing "group" (Recommended)".
- On sharing: "Free can share. But joining requires paid plan." and "Either owner or friend should have Pro plan. If owner has Pro plan it has limit on shared projects and number of collaborators without plan. If user has Pro plan it can join any project and this does not consume quota."

`origin/main` (`0344c55`) cannot serve that. This is a code reading, not a run.

**Create**

- `POST /v0/datatug/projects/create_project?store=firestore` decodes only `title` (`api4datatug/http_project_create.go:21-24`). It writes a personal `ext/datatug/projects/{id}` with `userIDs` set (`facade4datatug/project_create.go:60-85`).
- `create_shared_project` (`api4datatug/routes.go:93`) needs an existing Space. Outside Business, it always checks live Pro quota (`facade4datatug/shared_project_activation.go:99-115`). Free has zero protected projects (`facade4datatug/plan_read.go:388`).
- No endpoint creates the Space.
- Neither create path makes an environment. Board reads and saves need one: `api4datatug/http_shared_project_assets.go:61-66`.

**Read authority**

- `readSharedProjectQueryAccess` (`facade4datatug/shared_project_query.go:350-420`) admits only `access == "protected"` projects with no `userIDs`. It requires a paid admission (`readLinkedProjectAdmissionForBusinessMode`, :368). The caller needs a project role (`viewer`, `contributor` or `owner`, `models4datatug/project_roles.go`) on their own active Space contact in the Linkage graph.
- `ai_eligibility` has the same `protected` gate (`facade4datatug/shared_project_ai_eligibility.go:108,155`).
- No endpoint assigns a role. No endpoint reads the role assignments.

**Connections**

- `connection_catalog` for a Space project returns the same pinned `datatug/connections/demo-db.json` for every project (`api4datatug/http_shared_project_queries.go:221-233, 314-331`).
- Its entries carry what the web runtimes require: `descriptor`, `fixtureSha256`, `browserFixture` (for `chinook-sqlite` and `northwind-sqlite`), `source`, `query: "ovdb-read"` and `environments: ["dev"]`.
- No endpoint writes a project's own entries.

**Invites**

- The Sneat invite flows exist: contactus `POST /v0/contactus/create_member` (`sneat-co/contactus` `backend/api4contactus/routes.go:16`), and invitus `create_invite_for_member`, `invite_link_for_member` and `accept_personal_invite` (`sneat-co/sneat-core-modules` `invitus/api4invitus/routes.go`). `POST /v0/space/join_info` is registered in `spaceus/api4spaceus/routes.go:20`, with facade `invitus/facade4invitus/join_info.go`.
- Accepting writes Space membership with no product check.
- An invite carries no project reference (`invitus/dbo4invitus/invite_base.go`).

## Behavior

### REQ: create-cloud-project

`POST /v0/datatug/projects/create_cloud_project` requires authentication. Body:

```json
{ "commandID": "<client-minted; ValidateSharedProjectIdentifier>",
  "title": "<ValidateSharedProjectTitle>" }
```

One command does all of the following:

1. **Creates a `group` Space** titled after the project, through `facade4spaceus.CreateSpaceTxWorker`. The Space type comes from a DataTug `extension.SpaceRegistrationProfile` declaring `group`, and the request cannot name a type. That profile is the single DataTug profile; one profile per extension is allowed (`sneat-go-core` `extension/space_registration.go`). Business keeps creating `company` Spaces through checkout. This feature calls `CreateSpaceTxWorker` rather than `RegisterSpace` because `RegisterSpace` is resumable but not atomic (its doc in `register_space.go`), and this command needs the Space, the project, the owner edge and the environment in one transaction. The type is still read from the profile, so decision 0006 holds. The creator gets `CreateSpace`'s creator roles (member, creator, owner, contributor). `datatug` is appended to the Space's `Modules`.
2. **Creates the project** at `spaces/{spaceID}/ext/datatug/projects/{projectID}` (`NewSharedProjectRecord`), with:
   - `access: "private"`;
   - no `userIDs`;
   - `connectionCatalog: "own"`;
   - an empty `connections` map;
   - `connectionsRevision: 1`;
   - `dedicatedSpace: true`: the mark that this Space was created for this project ([REQ:dedicated-space-mark](#req-dedicated-space-mark));
   - an owner role edge from the creator's Space contact (`ProjectOwnerContactProof` and its Linkage edge, as `create_shared_project` records it).
3. **Creates the project's `dev` environment** through the existing hosted environment model (as `environment/create_environment` does). This matches the pinned catalog's `environments: ["dev"]`, and board reads and saves need it.

All writes run in one transaction: an error after any write leaves no Space, no project, no edge and no environment. The Space id and project id are derived from `(actor, commandID)`. Replaying the same command returns the same ids. The same `commandID` with a different title returns `409`.

No plan or quota is checked or consumed. The response is `201 {"spaceID","projectID","environmentID":"dev"}`.

`create_project?store=firestore` and `create_shared_project` stay registered for existing clients.

### REQ: private-owner-authority

The owner of a `private` Space project created by `create_cloud_project` reads and writes it without a paid admission. Two admission checks are skipped for that owner only:

- `readLinkedProjectAdmissionForBusinessMode` (`shared_project_query.go:368`), for reads;
- `verifyQueryProjectWriteService` (`shared_project_query.go:421-426`), the write-service check that guards `save_query`.

Nobody else skips them: any other caller on a `private` project gets the existing non-disclosing denial.

Gates that change to admit the owner of a `private` project:

- `readSharedProjectQueryAccess` (:364 access check, :368 admission). These serve `project_summary`, `capabilities`, `connection_catalog`, `all_queries`, `query_revision` and `save_query`.
- The shared asset reads and saves for boards (`all_boards`, `board`, `save_board`).
- `environments/state` and `environment/create_environment` for the project's own environments.
- `ai_eligibility` ([REQ:ai-eligibility](#req-ai-eligibility)).

Gates that deliberately stay unchanged, so these features remain unavailable on a `private` project:

- `POST /v0/datatug/queries/run_query`, which goes `DetectiveService.RunSavedQuery` → `detectiveExecutionAccess` → `verifyQueryProjectWriteService` (`facade4datatug/detective.go:306-317`). It stays refused on `private` projects. This feature adds an explicit refusal of `private` projects at the start of `detectiveExecutionAccess`, so the owner skips above do not open `run_query`. Boards and chat on these projects execute fixture-backed entries in the browser (journey REQ browser-execution-target).
- Detective (`facade4datatug/detective.go:335`);
- Business activity binding (`facade4datatug/business_activity_binding.go:81`);
- Watch, Work and shipping.

### REQ: project-connections

`POST /v0/datatug/connections/save_connection` takes:

```json
{ "storage": "firestore", "spaceID": "…", "project": "…", "operationId": "…",
  "ifMatch": "<connectionsRevision>",
  "demoDb": "chinook" | "northwind" }
```

- The caller needs a role with `CanSaveShared` (owner or contributor).
- The server copies the pinned `<demoDb>-sqlite` entry of `demo-db.json` verbatim into `connections[<entry id>]` on the project document and increments `connectionsRevision`. The server does not fetch anything, so no URL is validated and no fixture is re-hashed.
- Adding an entry that is already present returns the current revision and changes nothing.
- An identical retry returns the stored response. A stale `ifMatch` returns `409`.
- v1 accepts only `chinook` and `northwind`, the two pinned `-sqlite` entries that carry `browserFixture`. The map holds at most those two. Entries never carry credentials.
- Any other value returns `400 unsupported_demo_db`.

Removing a connection is Later.

### REQ: per-project-connection-catalog

`GET /v0/datatug/projects/connection_catalog?storage=firestore` decides by the project's `connectionCatalog` field:

- `"own"`: it serves `{format, connections}` built from the project's `connections` map. The response keeps `demo-db.json`'s top-level `format`, and its `ETag` is `connectionsRevision`. A new project returns an empty `connections` list.
- Absent (a legacy Space project): it keeps serving the pinned demo catalog unchanged.

The field is what tells the two cases apart, never whether the map is empty. Read authority is the existing `SharedProjectQueryCapabilities`, as widened by [REQ:private-owner-authority](#req-private-owner-authority).

### REQ: share-and-join

This sequence is written identically in `first-cloud-project-journey` REQ share-with-a-friend.

**Canonical share sequence.** This block is identical in `first-cloud-project-journey` and `first-cloud-project-endpoints`.

1. The owner (Free or Pro) calls `create_invite` with a role (default `viewer`). The server writes a Space contact with no user linked, a Sneat invite, and a pending `invites[<inviteID>]` record on the project. This consumes no quota and writes no role edge. The project stays `private`.
2. The friend opens `/join/group?id=<inviteID>&project=<projectID>#pin=<pin>` on the DataTug app, which shows `join_info`, and signs in at Join.
3. The page calls `join_eligibility`, which has no side effects.
4. The friend presses Join, which calls `join_project`. Before any write, the server allows the join if the joiner has their own Pro (no owner quota consumed), or if the owner has Pro with quota left (owner quota consumed). Otherwise it returns `402 plan_required`, writes nothing, and the invite stays pending.
5. If allowed, the server claims the invite (the user becomes a Space member), writes the role edge, removes the pending record, sets `protected` on the first join, and returns the project ref.
6. The app navigates to `/space/{spaceID}/store/firestore/project/{projectID}/overview`.

**Invite.** `POST /v0/datatug/projects/create_invite` takes:

```json
{ "storage": "firestore", "spaceID": "…", "project": "…", "operationId": "…",
  "role": "viewer" | "contributor",
  "channel": "link" | "email", "email": "<when channel is email>" }
```

- The caller needs `CanManageAssignments` (owner). The owner's plan is never checked, so any owner, Free or Pro, may invite.
- The endpoint reuses the Sneat facades in-process:
  1. contactus `create_member` writes a Space contact with no user linked. That grants nothing, because read authority needs an active contact whose `userID` is the caller.
  2. invitus creates the invite.
  3. The endpoint records `invites[<inviteID>] = {contactID, role, createdAt}` on the project document.
- No role edge is written, no quota is consumed, and access stays `private`.
- The response is `{inviteID, pin, joinUrl}`. `joinUrl` is `https://<app host>/join/group?id=<inviteID>&project=<projectID>#pin=<pin>`, where `<app host>` is the configured DataTug app origin.
- The invite text says DataTug: "<owner> invited you to the DataTug project "<title>"".
- `channel: "email"` needs an invitus change, because `send_invite.go:136-138` builds `sneat.app/pwa` links with Sneat copy. invitus must accept a product host and template. Until it does, `channel: "email"` returns `501 email_invites_unavailable`, and `link` works.

**Eligibility.** `GET /v0/datatug/projects/join_eligibility?storage=firestore&spaceID&project&inviteID` is authenticated and has no side effects. It returns:

- `{"allowed": true, "basis": "joiner_pro" | "owner_quota"}`, or
- `{"allowed": false, "reason": "plan_required", "upgradeUrl": "…"}`.

Given a valid pin, both responses also carry the project `title`, so the join page can show it. `join_info` carries no project, and a non-member cannot read the project summary.

**Join.** `POST /v0/datatug/projects/join_project {storage, spaceID, project, inviteID, pin}` is authenticated.

1. Before any Sneat write, it validates the invite and pin through invitus. It reads the pending record, and decides eligibility from current plans:
   - **(a) The joiner holds their own current Pro (or a higher paid plan).** The join is allowed, and the owner's quota is not consumed.
   - **(b) Otherwise, the owner holds current Pro, and the owner's quota allows one more shared project (when no collaborator has yet joined this project under the owner's plan) and one more planless collaborator on this project.** The join is allowed, and that quota is consumed.
   - **(c) Otherwise,** the endpoint returns `402 plan_required` with the plan's `upgradeUrl`. It writes nothing: no Space member, no user link, no role edge, no quota and no access change. The invite stays pending and valid until it is accepted or expires.
2. On (b), it first reserves the owner-quota slot in a DataTug transaction. The transaction rechecks the quota and writes `quotaReservations[<inviteID>]` on the project document, counted against the owner's quota as if consumed. This happens before the claim, so two joiners racing for the last slot cannot both pass: the second sees the slot taken and gets (c). A failed claim releases the reservation. A reservation that is not finalized is released by the next `join_project` or `join_eligibility` on that project.
3. On (a) or (b), the endpoint does the following and returns `{spaceID, projectID, role}`:
   1. Claims the invite through the invitus claim facade, which links the user and makes them a Space member.
   2. Writes the project–contact role edge from the pending record through the Linkage graph (`NewProjectContactLinkageRecord`, `contract4linkage`).
   3. Removes the pending record.
   4. On the project's first join, sets `access: "protected"`, records the quota or admission basis, and turns the reservation into consumed quota.
4. `ClaimPersonalInvite` runs its own transaction (`claim_personal_invite.go:81-84`), so steps 3.1–3.4 cannot share one. They are idempotently resumable by `inviteID`: a retry after a crash completes the remaining steps and never charges quota twice.
5. A member admitted under (a) whose own Pro later ends is not removed. That member's AI and save rights follow [REQ:ai-eligibility](#req-ai-eligibility) and the existing ended-plan rules.

**Read authority for protected cloud projects.** A `protected` project created by `create_cloud_project` admits:

- its owner;
- a member admitted under (b), through the owner's admission;
- a member admitted under (a), through that member's own current paid plan.

All of them also need their role edge.

**Access read.** `GET /v0/datatug/projects/project_access?storage=firestore&spaceID&project` returns:

```json
{ "you": "<role>",
  "members": [{"contactID","title","role","basis":"owner"|"joiner_pro"|"owner_quota"}],
  "pending": [{"inviteID","contactID","title","role","createdAt","wouldJoin":"allowed"|"needs_pro"|"owner_quota_full"}] }
```

- The `members` and `pending` lists are returned to an owner only. Any other member sees only `you`.
- `wouldJoin` is computed when read, for a joiner without a plan, from the owner's current plan and quota. Nothing is recorded.

### REQ: ai-eligibility

`GET /v0/datatug/projects/ai_eligibility` for a project created by `create_cloud_project` decides as follows:

- **The project's owner:** metered on their own personal plan, either the Free allowance or Pro, as the plans contract meters personal use.
- **A member who holds their own current Pro:** metered on it.
- **Any other member:** metered on the owner's plan, which works as the sponsor. A Free owner's plan does not cover members, so that member gets `{aiAllowed:false, reason:"plan_required"}`.

Everyone else gets the existing refusal. Projects not created by `create_cloud_project` keep the current sponsor rule unchanged.

### REQ: plan-limits

The owner's quota under (b) reuses the existing plan limits. `protectedProjects` is the number of the owner's projects with at least one collaborator admitted under the owner's plan. `protectedProjectUsers` is the number of people per project, including the owner.

The counting rule changes: only collaborators admitted under (b) count, and Pro joiners admitted under (a) never do. This PR adds that sentence to `plans-and-ai-metering` REQ plan-record. The Pro numbers stay configuration. See Open Questions.

### REQ: dedicated-space-mark

`create_cloud_project` writes `dedicatedSpace: true` on the project record it creates, in the same transaction as the Space. Only this endpoint sets it. A project without the mark, including any project in a Space created another way, never causes its Space to be deleted. This mark is the only part of [REQ:space-project-delete-archive](#req-space-project-delete-archive) that this feature's builders implement.

### REQ: space-project-delete-archive

**Owner.** The `cloud-project-delete-archive` session builds this as its follow-up after `datatug/backend#127` and `datatug/datatug-apps#628` (founder, 2026-10-29: "Yes, hand it over"). This spec only holds the requirement. #127 covers only personal `ext/datatug/projects/{id}`.

The endpoints build on the existing hosted item-lifecycle model: `facade4datatug/project_lifecycle_service.go`, `SharedProjectLifecycleStore`, which does soft archive and restore with operation receipts, and `/v0/datatug/projects/lifecycle/*`. They are scoped by `storage=firestore`, `spaceID` and `project`.

- **Archive and restore.** These need `CanManageAssignments` (owner). Archive sets the project's archived state, so every member's list hides it. Restore clears it. The Space, its members, the role edges and pending invites stay, and access by link keeps working. No quota changes.
- **Delete.** Owner only, with a `confirmTitle` that must equal the project title. Delete:
  - removes the project record, its `connections`, `invites` and `quotaReservations`, and its environments and assets;
  - removes every project role edge, so all members lose project access;
  - revokes every pending invite through invitus;
  - releases the owner's shared-project slot and every collaborator slot the project consumed.
- **The Space on delete.** The Space is deleted only when the project carries `dedicatedSpace: true` and the Space holds no other DataTug project and no other extension data. A missing mark means never delete the Space. `sneat-core-modules` `spaceus` has no Space-delete facade on `origin/main`, so this needs a new one there. Until it exists, the emptied dedicated Space is left in place and DataTug lists ignore it. Spaces carry no billing, because plans belong to users, so there is nothing to cancel.
- Restoring after delete is out of scope.

### REQ: board-widget-from-query

"Add to dashboard" needs no new endpoint. The client builds a saved-query widget and saves it through the existing `POST /v0/datatug/boards/save_board` in the `dev` environment. A new board is sent with `ifNoneMatch`, and an existing board with `ifMatch` (`shared-project-assets` REQ api-and-atomic-save). That endpoint already validates the saved-query reference and refuses inline SQL and rows. On a `private` project, [REQ:private-owner-authority](#req-private-owner-authority) admits its owner.

### REQ: coordination

**Delete and archive.** The parallel task `cloud-project-delete-archive` (`datatug/backend#127`) adds `delete_project` and `archive_project` for personal cloud projects. Implementation rebases on it. Space-backed delete and archive are specified in [REQ:space-project-delete-archive](#req-space-project-delete-archive) and built by that session's follow-up. This feature builds only [REQ:dedicated-space-mark](#req-dedicated-space-mark).

**Storage.** No new root collection is created (`firestore-approved-root-collections`). Every DataTug record this feature writes lives in one of two places:

- `spaces/{spaceID}/ext/datatug/projects/{projectID}`, holding the project fields, `connections`, `invites` and environments;
- the existing Space, contactus, invitus and Linkage records that the reused facades write.

## Acceptance Criteria

### AC: create-new-space-project

Given an authenticated Free user, when `create_cloud_project` is called with title `My first project`, then the response is `201` with `environmentID: "dev"`, and:

- a `group` Space titled `My first project` exists, with `datatug` in `Modules` and the user as owner, and the user's `spaces` map lists it;
- the project at `spaces/{spaceID}/ext/datatug/projects/{projectID}` has `access: "private"`, `connectionCatalog: "own"` and an owner role edge to the user's contact;
- the `dev` environment exists;
- no quota record was written.

### AC: create-idempotent

Given a `create_cloud_project` command whose transaction fails after the Space write (injected failure), then no Space, project, edge or environment exists, and the user's `spaces` map is unchanged. Replaying the command then creates all four.

Given a completed `create_cloud_project` command, when it is replayed, then the same ids are returned, and exactly one Space, one project and one `dev` environment exist. The same `commandID` with a different title returns `409`.

### AC: run-query-refused-on-private

Given the new `private` project and its owner, when the owner calls `POST queries/run_query` for a saved query, then it is refused with the existing non-disclosing denial, while `save_query` by the same owner succeeds.

### AC: owner-reads-private-project

Given the new `private` project, when its owner calls `project_summary`, `connection_catalog`, `all_queries`, `save_query`, `all_boards` and `save_board` (in `dev`), and `environments/state`, then each one succeeds. Another authenticated user gets the existing non-disclosing denial. Detective reads on the project stay refused.

### AC: connection-save-and-catalog

Given the new project, when the owner calls `save_connection {demoDb:"chinook"}`, then `connection_catalog` returns exactly one entry, byte-equal to the pinned `chinook-sqlite` entry, including `fixtureSha256` and `browserFixture`, under a new `ETag`.

- The same call again returns the same revision.
- `demoDb:"pubs"`, `demoDb:"mysql"`, a stale `ifMatch` and a `viewer` caller are each refused, with no write.
- Before any save, the catalog is an empty list.
- A legacy Space project with no `connectionCatalog` field still returns the pinned demo catalog.

### AC: invite-without-plan

Given a Free owner, when `create_invite {role:"viewer", channel:"link"}` is called, then:

- the response carries a `/join/group?id=…&project=…#pin=…` link;
- the project stays `private`;
- no role edge or quota is written;
- `project_access` lists the invite as pending with `wouldJoin: "needs_pro"`.

`channel:"email"` returns `501 email_invites_unavailable` until invitus supports a DataTug host and template.

### AC: join-pro-joiner

Given a Free owner's pending invite and a joiner with current Pro, when the joiner calls `join_project`, then:

- the joiner is a Space member with the `viewer` role edge;
- the project is `protected`;
- no owner quota is consumed, and `project_access` shows `basis: "joiner_pro"`;
- the joiner's `connection_catalog`, `all_queries` and `all_boards` reads succeed, and `save_query` is refused.

### AC: join-owner-quota

Given a Pro owner with quota left and a joiner without a plan, when the joiner joins, then quota is consumed once and `basis: "owner_quota"`. Replaying `join_project` charges nothing more. Given the owner's quota is full, `join_eligibility` returns `allowed:false`, and `join_project` returns `402` with no writes.

Given one owner-quota slot left and two joiners without a plan calling `join_project` concurrently, then exactly one joins. The other gets `402` and is not a Space member, and the quota ends exactly full. Given a reservation whose claim failed, the slot is free again for the next join.

### AC: join-refused-no-side-effects

Given a Free owner and a Free joiner, when the joiner calls `join_project`, then the response is `402 plan_required`. A before-and-after snapshot of every key the facades touch shows no change: no Space member, no user link on the contact, no role edge, no quota and no access change. The invite still validates, and after the joiner gets Pro the same call succeeds.

### AC: ai-eligibility-rules

Given a project from `create_cloud_project`, then:

- its Free owner gets `aiAllowed:true`, counted on their own Free allowance;
- a Pro member gets `aiAllowed:true`, counted on the member's own plan;
- a member admitted under a Pro owner's quota is counted on the owner's plan;
- a stranger gets the existing refusal.

### AC: space-project-archive-restore

This AC is owned by `cloud-project-delete-archive`. Given a Space project with a member, when the owner archives it, then neither user's list shows it, the member's reads still succeed, and quota is unchanged. Restore reverses it. A non-owner's archive is refused.

### AC: space-project-delete

This AC is owned by `cloud-project-delete-archive`.

Given a `create_cloud_project` project with a member and a pending invite, when the owner deletes it with the matching `confirmTitle`, then:

- the project and its edges are gone, and the member's reads are denied;
- the invite no longer validates;
- the owner's quota slots are released;
- the dedicated Space is deleted, because it held nothing else.

Given a project without `dedicatedSpace: true`, or a Space holding other data, the Space stays. A wrong `confirmTitle` or a non-owner caller deletes nothing.

### AC: no-new-roots

Given the full test run of these endpoints against the in-memory database, then the root collection of every written key is in the approved-roots registry (`sneat-co/sneat-go-core` `firestorepolicy/root-collections.json`). Every DataTug-owned key is under `spaces/{spaceID}/ext/datatug/…`. The test lists every written key and fails on any other DataTug-owned path.

## Out of Scope

- The web UI, the video panel and the journey end-to-end test (see `first-cloud-project-journey`).
- Hosting or proxying OVDB data. The browser runtime reads DemoDB.dev and the app's showcase assets directly.
- GitHub-store and agent-served projects.
- Migrating existing personal `ext/datatug/projects` records.
- Building Space-backed delete and archive. They are specified here, but the `cloud-project-delete-archive` session builds them ([REQ:space-project-delete-archive](#req-space-project-delete-archive)).

## Later

- The `pubs`, `sakila`, `adventureworks` and `employees` picks. Their pinned entries have no `browserFixture`, so they need a runtime path first.
- `remove_connection`, and arbitrary OVDB addresses. Arbitrary addresses need an unpinned-manifest runtime mode with its own security requirement.
- Creating a cloud project in an existing Space.
- A server-synced `ui_preferences` endpoint for the Overview video panel.
- Email invites, once invitus accepts a product host and template.
- Deriving a project role from the Space member role in dedicated Spaces, instead of a separate role edge.

## Open Questions

1. **Pro quota numbers.** This is the same question as Open Question 1 of `first-cloud-project-journey`. Suggested default: keep the current Pro catalogue of 5 shared projects and 5 people per project, including the owner. That allows 4 collaborators without a plan per project, and Pro joiners are never counted. The alternative is one pool across projects, which needs a new limit field.

---
*This document follows the https://specscore.md/feature-specification*
