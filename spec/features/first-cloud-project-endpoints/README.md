---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: First cloud project endpoints

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=request-change) |
**Status:** Draft
**Source Ideas:** —

**Used by:** [`first-cloud-project-journey`](https://github.com/datatug/datatug-apps/tree/main/spec/features/first-cloud-project-journey) in `datatug/datatug-apps`. That feature holds the user journey, its stage results and the whole-journey e2e test. This one holds the server contract.

## Summary

Backend endpoints for the first DataTug Cloud project journey: create a project in a new dedicated Space in one call, add and remove OVDB database connections on a Space project, serve a per-project connection catalog, and store the signed-in user's Overview video-panel preference.

## Problem

`origin/main` (`0344c55`, read, not run) cannot serve the journey.

**Create.** `POST /v0/datatug/projects/create_project?store=firestore` decodes only `title` (`api4datatug/http_project_create.go:21-24`). It writes a personal `ext/datatug/projects/{id}` with `userIDs` (`facade4datatug/project_create.go:60-85`) and silently drops `spaceID` and `billingIntent`. `POST /v0/datatug/projects/create_shared_project` (`api4datatug/routes.go:93`) needs an existing Space. It always checks live Pro quota through `EnsureProtectedProjectQuotaForCreate` (`facade4datatug/shared_project_activation.go:99-115`), unless the binding is Business. Every Free plan has zero protected projects (`facade4datatug/plan_read.go:388`). So a Free user cannot get a Space project, and no endpoint creates the Space.

**Read authority.** It admits only `access == "protected"` projects with no `userIDs` (`facade4datatug/shared_project_query.go:364`). The caller must hold a project role (`viewer`, `contributor` or `owner`, `models4datatug/project_roles.go`) on their own Space contact in the Linkage graph (`shared_project_query.go:367-418`). No endpoint assigns that role.

**Connections.** `GET connection_catalog` for a Space project returns the same pinned demo catalog (`template4datatug` `datatug/connections/demo-db.json`) for every project (`api4datatug/http_shared_project_queries.go:221-233, 314-331`). No endpoint writes a project's database entries. The web app's `POST <api>/datatug/dbserver-add` is not registered here.

**Preferences.** No per-user preference endpoint exists. The only per-user DataTug writes are favorites (`routes.go:28-29`), in the backend-written `users/{uid}/ext/datatug` record.

## Behavior

### REQ: create-cloud-project

`POST /v0/datatug/projects/create_cloud_project` requires authentication. The body is:

```json
{ "commandID": "<client-minted, ValidateSharedProjectIdentifier>",
  "title": "<ValidateSharedProjectTitle>",
  "space": { "new": true } | { "spaceID": "<existing>" },
  "billingIntent": "personal_pro" | "space_business" | omitted }
```

**With `space.new`,** one command does the following:

1. Creates a Space titled after the project through the Sneat Space facade. It uses `facade4spaceus.CreateSpaceTxWorker`, or `RegisterSpace` with a DataTug `extension.SpaceRegistrationProfile`, never a hand-written Space record (`reuse-existing-sneat-code`). The profile supplies the Space type (see Open Questions), so the request cannot name one. The creator gets the roles `CreateSpace` grants (member, creator, owner, contributor). The Space's `Modules` includes `datatug`.
2. Creates the project at `spaces/{spaceID}/ext/datatug/projects/{projectID}` (`NewSharedProjectRecord`).
3. Links the creator's Space contact to the project with the project role `owner`, recorded as `ProjectOwnerContactProof` plus the Linkage edge, as `create_shared_project` does today.

**With `space.spaceID`,** the caller must already be an owner or admin of that Space. A `personal` Space is refused with `400 space_not_shareable`. Only steps 2 and 3 run.

**Atomicity.** Use one transaction where the Space facade allows it (`CreateSpaceTxWorker` takes a transaction). Otherwise the command must be idempotently resumable. The Space's `RequestID` and the project id are derived from `(actor, commandID)`. Replaying the same command returns the same `{spaceID, projectID}`. It never creates a second Space and never leaves a Space without its project once a replay has completed. A different payload under the same `commandID` returns `409`.

**Access and plan.** The project's access is decided by the Free and sharing answer in Open Questions. Under the recommended answer, every new project starts with `access: "private"`: owner only, no `userIDs`, no plan quota consumed. It becomes `"protected"` only through [REQ:assign-project-role](#req-assign-project-role). `billingIntent` keeps its current meaning for Business Spaces and grants no access. Shared read and write authority, today `access == "protected"` only, must also admit the owner of a `private` Space project. It must not admit anyone else.

**Response.** `201 {"spaceID","projectID","spaceType","access"}`.

**Coexistence.** `create_project?store=firestore` and `create_shared_project` stay registered for existing clients. The journey's client stops calling the first one.

### REQ: project-connections

Three endpoints manage a Space project's database entries:

- `POST /v0/datatug/connections/save_connection` takes `{storage:"firestore", spaceID, project, operationId, ifNoneMatch:true | ifMatch:"<revision>", connection:{id, title, kind:"ovdb", address}}`. It requires a project role with `CanSaveShared` (owner or contributor).
- `address` is an `https` URL with no user info, no query secrets and no fragment. It is either an OVDB browser manifest (`…/ovdb-database.json`) or an OVDB API database URL (`…/ovdb/v1/databases/<name>`). The server stores the address and never fetches it. The client and the browser runtime fetch it.
- `id` matches `^[A-Za-z0-9_-]{1,128}$`. A project holds at most 50 connections.
- `POST /v0/datatug/connections/remove_connection` takes `{storage, spaceID, project, operationId, id, ifMatch}`.

Both endpoints use the same receipt and retry shape as `save_board` (`shared-project-assets`):

- every rights and condition read happens before the first write;
- an identical retry returns the stored response;
- a changed payload or a stale condition returns `409`.

Entries live inside the project's own Space-bounded record, either a `connections` map on the project document or a `connections` subcollection under `spaces/{spaceID}/ext/datatug/projects/{projectID}`. No new root collection is created (`firestore-approved-root-collections`). Credentials are never stored. A non-OVDB kind is refused with `400 unsupported_connection_kind`.

### REQ: per-project-connection-catalog

`GET /v0/datatug/projects/connection_catalog?storage=firestore` serves the project's own entries, in the same catalog JSON shape as `demo-db.json`, with `ETag` set to the connections revision. A project created by `create_cloud_project` starts with an empty catalog. A Space project created earlier, with no stored entries, keeps getting the pinned demo catalog, so existing projects and demos do not change. The read authority is the existing `SharedProjectQueryCapabilities` check.

### REQ: assign-project-role

`POST /v0/datatug/projects/assign_project_role` takes `{storage:"firestore", spaceID, project, operationId, contact:{spaceID, contactID}, role:"viewer"|"contributor", ifMatch}`. It requires `CanManageAssignments` (owner). It writes the project–contact role edge through the existing Linkage graph (`models4datatug.NewProjectContactLinkageRecord`, `contract4linkage`), never a new membership list.

The first assignment turns a `private` project into `protected`. In the same transaction, it checks and charges the payer's current `protectedProjects` and `protectedProjectUsers` quota and writes the project's paid admission. This promotion is new work: the existing admission path (`readPaidAdmission`, `shared_project_admission.go:89`) is create-time only and keyed to a `SharedProjectCreateBinding`. The promotion reuses its quota and admission records and checks rather than adding a second quota model. A Free payer gets `402 plan_required` with the plan's `upgradeUrl`. A full project gets `409 project_users_exhausted`. Removing a role is the same call with `role: null`.

The contact must be a contact of the same Space. The Sneat flows create it: `POST /v0/contactus/create_member` (`sneat-co/contactus` `backend/api4contactus/routes.go`), then `create_invite_for_member` or `invite_link_for_member`, then `accept_personal_invite` (`sneat-co/sneat-core-modules` `invitus/api4invitus/routes.go`). The role is assigned right after `create_member`, before the friend accepts. DataTug does not add its own invite or member endpoints. Once the invited user accepts, the contact's `userID` is set. The existing read authority then admits that user with the assigned role, and no further DataTug call is needed.

### REQ: ui-preferences

Two endpoints store the signed-in user's own UI preferences:

- `GET /v0/datatug/user/ui_preferences` returns `{"overviewVideoPanel":"expanded"|"collapsed"|"hidden"}`. When nothing is stored, it returns the default `expanded`.
- `POST /v0/datatug/user/ui_preferences` takes the same object and merges into the field path `ui.overviewVideoPanel` of `users/{uid}/ext/datatug`. That is the record favorites already use, so there is no new collection. `models4datatug.UserExt` gains an optional `ui` object, and its JSON-contract test is updated to match. The value is a closed enum of at most 32 bytes. Any other key is refused.

These are per-user settings, not Space data, so they stay on the user's extension record. Both require authentication.

### REQ: private-project-ai-eligibility

`GET /v0/datatug/projects/ai_eligibility` today refuses any project whose access is not `protected` (`facade4datatug/shared_project_ai_eligibility.go:108,155`). For a `private` Space project, it returns `{"aiAllowed": true}` only to the project's owner, proved through the same owner role edge. The owner is metered on their own personal plan: the Free allowance or Pro, exactly as the plans contract meters standalone personal use, with no project sponsor. Any other caller gets the existing non-disclosing refusal. A `protected` project keeps the current sponsor rule unchanged.

### REQ: board-widget-from-query

"Add to dashboard" needs no new endpoint. The client builds a saved-query widget and saves it through the existing `POST /v0/datatug/boards/save_board`: `ifNoneMatch` for a new board, `ifMatch` for an existing one (`shared-project-assets` REQ api-and-atomic-save). That endpoint already validates the saved-query reference and refuses inline SQL and rows. It must accept a board on a `private` project from its owner, following the authority change in [REQ:create-cloud-project](#req-create-cloud-project).

## Acceptance Criteria

### AC: create-new-space-project

Given an authenticated Free user, when `create_cloud_project` is called with `space.new` and title `My first project`, then the response is `201`. A Space titled `My first project` exists, of the profile's type, with `datatug` in `Modules` and the user as owner. The user's `spaces` map lists it. The project exists at `spaces/{spaceID}/ext/datatug/projects/{projectID}` with `access: "private"` and an owner role edge to the user's contact. No quota record was written.

### AC: create-idempotent

Given a completed or interrupted `create_cloud_project` command, when the same command is replayed, then the same `{spaceID, projectID}` is returned and exactly one Space and one project exist. The same `commandID` with a different title returns `409`.

### AC: create-in-existing-space

Given a user who owns a `group` Space, when `create_cloud_project` names that `spaceID`, then the project is created there and no Space is created. A `personal` Space returns `400 space_not_shareable`. A Space the caller does not own or administer returns `403`.

### AC: owner-reads-private-project

Given the new `private` project, when its owner calls `project_summary`, `connection_catalog`, `all_queries`, `save_query`, `all_boards` and `save_board`, then each succeeds. When another user calls them, the existing non-disclosing denial is returned.

### AC: connection-save-and-catalog

Given the new project, when the owner saves `{id:"chinook", kind:"ovdb", address:"https://demodb.dev/chinook/ovdb-database.json"}`, then `connection_catalog` returns exactly that entry with a new `ETag`, and `remove_connection` empties it again. An `http:` address, an address with user info, a sixty-first entry, or a `viewer` caller is refused with no write. An existing Space project with no entries still returns the pinned demo catalog.

### AC: assign-role-and-quota

Given a Pro owner and a Space member contact created by `create_member`, when the owner assigns `viewer`, then the project becomes `protected` and quota is charged once. After that contact's invite is accepted, that user's `connection_catalog`, `all_queries` and `all_boards` reads succeed while `save_query` is refused. Given a Free owner, the same call returns `402 plan_required` and changes nothing.

### AC: private-project-ai

Given a Free owner of a new `private` Space project, when they call `ai_eligibility`, then `aiAllowed` is `true` and a question is counted against their own Free allowance. Another user calling it gets the existing refusal. A `protected` project's response is unchanged.

### AC: ui-preferences-roundtrip

Given an authenticated user, when `overviewVideoPanel: "collapsed"` is posted, then a later `GET` from another session returns `collapsed`. An unknown value or key is refused. With nothing stored, `GET` returns `expanded`. An unauthenticated call returns `401`.

### AC: no-new-roots

Given the full test run of these endpoints against the in-memory database, then every written key's root collection is in the approved-roots registry (`sneat-co/sneat-go-core` `firestorepolicy/root-collections.json`). Every DataTug record this feature writes is under `spaces/{spaceID}/ext/datatug/…` or `users/{uid}/ext/datatug`. The test lists every written key and fails on any other DataTug-owned path.

## Out of Scope

- The web UI, the video panel and the journey e2e test (see `first-cloud-project-journey`).
- Hosting or proxying OVDB data. The browser runtime reads DemoDB.dev directly.
- GitHub-store and agent-served projects.
- Migrating existing personal `ext/datatug/projects` records.

## Open Questions

1. **Space type for a project's own Space**, either an existing `group` or a new `project` type. This is the same founder question as Open Question 1 of `first-cloud-project-journey`, where the recommendation, the reasons and the cost of each option are written down. Every requirement here works with either answer, because the type lives only in the DataTug registration profile.
2. **Free users and sharing.** This is the same question as Open Question 2 there. These requirements follow the recommendation: projects start `private` and free, and the first role assignment needs Pro. If the founder chooses the alternative, only the quota branch of [REQ:assign-project-role](#req-assign-project-role) changes.

---
*This document follows the https://specscore.md/feature-specification*
