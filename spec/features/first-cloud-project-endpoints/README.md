---
format: https://specscore.md/feature-specification
status: Implementing
---

# Feature: First cloud project endpoints

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/first-cloud-project-endpoints?op=request-change) |
**Status:** Implementing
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

- `"own"`: it serves `{format, connections, connectionsRevision}` built from the project's `connections` map. The response keeps `demo-db.json`'s top-level `format`, and its `ETag` is `connectionsRevision`. The body repeats `connectionsRevision` as an integer, because a cross-origin browser cannot read the `ETag` header; the client sends it as `save_connection`'s `ifMatch`. A new project returns an empty `connections` list.
- Absent (a legacy Space project): it keeps serving the pinned demo catalog unchanged.

The field is what tells the two cases apart, never whether the map is empty. Read authority is the existing `SharedProjectQueryCapabilities`, as widened by [REQ:private-owner-authority](#req-private-owner-authority).

### REQ: share-and-join

This sequence is written identically in `first-cloud-project-journey` REQ share-with-a-friend.

**Canonical share sequence.** This block is identical in `first-cloud-project-journey` and `first-cloud-project-endpoints`.

1. The owner (Free or Pro) calls `create_invite` with a role (default `viewer`). The server writes a Space contact with no user linked, a Sneat invite, and a pending `invites[<inviteID>]` record on the project. This consumes no quota and writes no role edge. The project stays `private`.
2. The friend opens `/join/group?id=<inviteID>&project=<projectID>#pin=<pin>` on the DataTug app, which shows `join_info`, and signs in at Join.
3. The page calls `join_eligibility`, which changes no project or invite state but counts a PIN attempt.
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
  1. contactus writes a Space contact with no user linked, as `create_member` does (a person with the Space member role). That grants nothing, because read authority needs an active contact whose `userID` is the caller. The contact id is derived from the project and `operationId`.
  2. invitus creates the invite, or reuses the contact's pending link invite.
     invitus stamps the Space's invite gate `datatug.project_join` on it (see below).
  3. The endpoint records `invites[<inviteID>] = {contactID, role, createdAt, operationID}` on the project document.
- A retry with the same `operationId` is idempotent across both DataTug transactions: it returns the recorded invite, or, when the second transaction failed, adopts the contact and invite the first attempt wrote. It writes no second contact or invite. Once that invite is accepted, the same `operationId` returns `409`.
- Invites created by `create_invite` are product-gated; Sneat's generic accept refuses them (founder 2026-10-29). The gate is on the dedicated Space: `create_cloud_project` sets `inviteGate: "datatug.project_join"` (`host4datatug.ProjectJoinInviteGate`) on the Space in its creating transaction. invitus then stamps that gate on every personal invite minted into the Space, by any route, so an invite a member mints with Sneat's public `invite_link_for_member` or `create_invite_for_member` is gated too, and it refuses mass invites there. A claim of such an invite through `POST /v0/invites/accept_personal_invite` or `decline_personal_invite` gets `403` with a message that starts with `invite_gated` and writes nothing, so a friend becomes a Space member only through `join_project`, after its plan check. `join_info` still reads a gated invite. Spaces that predate the gate are stamped later, not by a mandatory migration: datatug-cloud's main bound these routes on 2026-10-29 at 21:16 UTC with a backend from before the stamp and picked the stamp up at 23:39 UTC, so a Space created in between has no gate. `create_invite` stamps a dedicated project's Space when the gate is missing, before it mints the invite (`host4datatug.gateProjectSpace`), and `invite-pin-sweep --apply` stamps the rest. Such a Space stays ungated until one of those runs, and a member can still mint short-pin invites into it through Sneat's public routes. `create_invite` refuses a Space that carries another product's gate, because `join_project` could not claim its invites. The mechanism is sneat-core-modules' Invite Product Gate (`SpaceDbo.InviteGate`, `ClaimPersonalInviteWithOptions` with `AllowGate`).
- An archived project refuses invites with `410 project_unavailable`.
- No role edge is written, no quota is consumed, and access stays `private`.
- The response is `{inviteID, pin, joinUrl}`. `joinUrl` is `https://<app host>/join/group?id=<inviteID>&project=<projectID>#pin=<pin>`, where `<app host>` is the configured DataTug app origin.
- The invite text says DataTug: "<owner> invited you to the DataTug project "<title>"".
- `channel: "email"` needs an invitus change, because `send_invite.go:136-138` builds `sneat.app/pwa` links with Sneat copy. invitus must accept a product host and template. Until it does, `channel: "email"` returns `501 email_invites_unavailable`, and `link` works.

**Eligibility.** `POST /v0/datatug/projects/join_eligibility {storage, spaceID, project, inviteID, pin}` is authenticated. Its only write is the pin attempt below. It is POST only, so the pin travels in the body and never in a query string that request logs and error breadcrumbs record. Errors keep the `{"error":{"code":…}}` body. It returns:

- `{"allowed": true, "basis": "joiner_pro" | "owner_quota"}`, or
- `{"allowed": false, "reason": "plan_required", "upgradeUrl": "…"}`.

Both responses need the invite's valid pin and also carry the project `title`, so the join page can show it. Without a valid pin (missing, wrong or expired), the response is the same `invite_invalid` refusal as for an unknown invite, so a caller who knows only the ids learns nothing about the owner's plan or quota. A member who already joined through the invite gets `allowed` and their own basis without the pin. `join_info` carries no project, and a non-member cannot read the project summary.

**Pin attempts.** Since sneat-core-modules v0.107.2 an invite into a gated Space has an 18-digit random pin, while an invite minted earlier may still have 4 digits. `join_eligibility` and `join_project` share one attempt limit per signed-in caller and invite:

- A caller gets 5 attempts in a 24-hour window that starts at their first attempt. A valid pin clears the count, so a friend's eligibility check and join do not add up.
- One transaction reads the count, refuses at the limit, compares the pin, and then writes the count up on a wrong pin or deletes it on a valid one, so parallel guesses cannot pass together. A valid pin with no count writes nothing. If the transaction fails, the call answers `503 unavailable` and spends no attempt.
- With no attempts left, both routes answer `429 invite_attempts_exceeded`, even for the right pin, so the refusal says nothing about the pin. Before that, a wrong pin stays `invite_invalid`.
- A right pin on an invite that is no longer usable counts like a wrong pin. A missing pin, a failed invite read, a member who already joined and an archived project spend no attempt.
- Other callers have their own count, so nobody can lock the invited friend out. For the same reason, each extra account gets its own attempts.
- The count is at `spaces/{spaceID}/ext/datatug/detectiveProjects/{scope}/cloudInviteAttempts/{sha256(actor, invite)}`, which Firestore rules keep from every client and the project purge removes.
- Sneat's public `POST /v0/space/join_info` (anonymous) and `POST /v0/invites/accept_personal_invite` still tell a right pin from a wrong one, with no limit. That is safe only for an 18-digit pin. A pending invite with a shorter pin must be revoked ([Open Questions](#open-questions)).

**Revoking short-pin invites.** `create_invite` derives its contact from the operation ID, so a new invite does not replace an older one on another contact. The operator command `invite-pin-sweep` in `datatug/datatug-cloud` (`host4datatug.SweepProjectInvitePins`) finds the pending invites with fewer than 18 digits in dedicated project Spaces. It only reports unless given `--apply`. With `--apply` it stamps ungated Spaces, revokes those invites through invitus' `RevokeSpaceInvites` as the Space's owner, and for every revoked invite removes the pending record and any abandoned quota reservation. A project slot that reservation held passes to another live reservation or returns to the project owner's quota. Invites with long pins are not touched. An invite or Space with another product's gate is reported as `foreign_gate` and left alone. A Space with no current owner is still stamped, but its short-pin invites stay pending and are reported as `no_space_owner`. A slot whose owner has no resolvable plan account stays held and is reported as `quota_slot_held`. The dry run predicts these rows with read-only lookups, so its `remaining` count matches what `--apply` would report unless the data changes in between. The command prints how many such rows remain and exits non-zero while any exist. It also exits non-zero when it finds no project Spaces, unless given `--allow-empty`, so a wrong project cannot look like success. A friend holding a revoked link gets `invite_invalid` and needs a new invite. Replaying the revoked invite's operation ID mints a new one; after a crash between the revoke and the record removal the replay returns the dead link until the sweep is rerun.

**Join.** `POST /v0/datatug/projects/join_project {storage, spaceID, project, inviteID, pin}` is authenticated.

1. Before any Sneat write, it refuses a deleted or archived project with `410 project_unavailable` ([REQ:dedicated-space-mark](#req-dedicated-space-mark)) and validates the invite and pin through invitus. It reads the pending record, and decides eligibility from current plans:
   - **(a) The joiner holds their own current Pro (or a higher paid plan).** The join is allowed, and the owner's quota is not consumed.
   - **(b) Otherwise, the owner holds current Pro, and the owner's quota allows one more shared project (when no collaborator has yet joined this project under the owner's plan) and one more planless collaborator on this project.** The join is allowed, and that quota is consumed.
   - **(c) Otherwise,** the endpoint returns `402 plan_required` with the plan's `upgradeUrl`. It writes nothing: no Space member, no user link, no role edge, no quota and no access change. The invite stays pending and valid until it is accepted or expires.
2. On (b), it first reserves the owner-quota slot in a DataTug transaction. The transaction rechecks the quota and writes `quotaReservations[<inviteID>] = {userID, reservedAt}` on the project document, counted against the owner's quota as if consumed. When the project's shared-project slot is not yet consumed, the same transaction increments the owner's `protectedProjectQuota.Allocated` and records the project-level `quotaSlot = {inviteID, userID, reservedAt}`. Reservations, the slot and the `members` records carry no plan, account, payer or subscription data, because every Space member can read the project document; the owner admission lives only in `projectAdmissions`, and the gates re-resolve a Pro joiner's personal account on each check. This happens before the claim, so two joiners racing for the last slot cannot both pass: the second sees the slot taken and gets (c). A failed claim releases the reservation and its slot. A reservation that is not finalized is released by the next `join_project` on that project. A retry by the same joiner reuses their reservation only while it is live; a stale one is decided again from current plans, so a retry after the owner's Pro lapsed gets `402` and writes nothing, and a joiner who now holds their own Pro joins as `joiner_pro`: their stale reservation and its slot go back to the owner. The finalize keeps the basis this step decided; it never turns a `joiner_pro` join into `owner_quota`. `join_eligibility` stays free of side effects and treats such a reservation as free.
3. On (a) or (b), the endpoint does the following and returns `{spaceID, projectID, role}`:
   1. Claims the invite through the invitus claim facade, which links the user and makes them a Space member. It is the only claim that passes `AllowGate("datatug.project_join")`.
   2. Writes the project–contact role edge from the pending record through the Linkage graph (`NewProjectContactLinkageRecord`, `contract4linkage`).
   3. Removes the pending record.
   4. On the project's first join, sets `access: "protected"` and records the member's basis. The first owner-quota join to finalize, whichever reservation held the slot, builds the owner admission from the owner's *current* plan and quota (re-verifying the owner's Pro; otherwise `402`) and takes over or clears `quotaSlot`. If the slot was already released, it charges the quota itself. A finalize uses and removes only the caller's own reservation, so a Pro user who opens a forwarded link never takes over another joiner's reservation.
   5. Writes the joiner's project brief ([REQ:space-project-listing](#req-space-project-listing)).
4. `ClaimPersonalInvite` runs its own transaction (`claim_personal_invite.go:81-84`), so steps 3.1–3.4 cannot share one. They are idempotently resumable by `inviteID`: a retry after a crash completes the remaining steps and never charges quota twice. Everything that can refuse without the claim (archived or deleted project, the invite's role, plans and quota) is decided before it. The finalize re-reads the project in its own transaction and refuses with `410 project_unavailable` a project archived since, so an archive that races the join admits no one.
   **Refused after the claim.** invitus cannot return a claimed invite to pending. A join refused once the caller has claimed the invite, in this call or in an earlier one that did not finish (an archive, a delete, or a lapsed owner plan or quota in between), therefore undoes the claim's effect: the caller leaves the Space through the claimed contact (contactus `remove_space_member`, whose self-removal is "leave the space"), then one DataTug transaction releases the caller's reservation and slot and removes the spent pending invite. The caller gets the refusal and keeps no Space-level read. Leaving comes first, so a failure in either step is returned and a retry repeats both. A fault that is not a refusal leaves the claim in place for the resume above. After the undo the invite is spent: a retry gets `invite_invalid` (or `410` while archived), and the owner invites again.
5. A member admitted under (a) whose own Pro later ends is not removed. That member's AI and save rights follow [REQ:ai-eligibility](#req-ai-eligibility) and the existing ended-plan rules.
6. Such a member also keeps Space-level direct read: Space members read `spaces/{s}/ext/datatug/projects/**` under the Firestore rules, which are not changed. This is accepted for v1 until a later change (founder 2026-10-29, Option A: "Gate the invites").

**Read authority for protected cloud projects.** A `protected` project created by `create_cloud_project` admits:

- its owner;
- a member admitted under (b), through the owner's admission;
- a member admitted under (a), through that member's own current paid plan.

All of them also need their role edge, and must still be a user of the project's Space: their user ID must be in the Space record's `userIDs`.

**Member removal.** Sneat's `remove_space_member` (an owner removing a member, or a member leaving) drops the contact's `member` role, its contactus brief and the user from `space.userIDs`, and keeps the contact's `status`, `userID` and the DataTug role edge. Every gate that admits a cloud member goes through `readCloudProjectParties` (read, write, `project_access`, `ai_eligibility`, the connection catalog, assets, `create_invite`, a `join_project` replay), which reads the Space record once per transaction and admits only parties whose user is in its `userIDs`. `userIDs` is the authority, not the contact's roles: only the gated invite claim of `join_project` adds to it and only `remove_space_member` removes from it, while any Space member can add the `member` role back to any contact through contactus `update_contact`. The finalize of a join requires it too, so a join undone after its claim can never be finalized later. A removed member's record and role edge stay and grant nothing; the integrity checks on them still fail closed (a broken edge, or a second owner, Space user or not). A private cloud project has one Space user, its owner, who cannot leave (contactus refuses removing the last user), so the private-owner gate is unchanged.

**Quota after removal.** The owner's per-project collaborator limit counts only owner-quota members who are still current parties through the contact they joined with, so a removed member frees their place at once. When the same person is invited again and joins through a new contact, the finalize replaces their earlier member record and removes both sides of its role edge in the same transaction, so they are one party and count once. The project's own slot is not returned: it stays consumed by the owner admission, as the protected-project inventory counts it, so no slot is handed off or refunded. No payer or account ID is written to the project document.

**Quick search is off for cloud projects.** The generic protected-project member check (quick search, the non-cloud AI path) refuses every project created by `create_cloud_project`, its owner included; quick search admits no cloud project member, current or removed.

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

The counting rule changes: only collaborators admitted under (b) count, and Pro joiners admitted under (a) never do. This PR adds that sentence to `plans-and-ai-metering` REQ plan-record. The Pro numbers stay configuration and keep their current values: `protectedProjects` 5 and `protectedProjectUsers` 5, including the owner. This is a lead decision, taken under the standing "recommended options are pre-approved" practice (2026-10-29).

### REQ: space-project-listing

This feature's builders build this. Client project lists come only from `users/{uid}/ext/datatug` project briefs. `create_shared_project` writes none (`facade4datatug/shared_project_create.go` has no `writeProjectBrief` call), so a Space project would appear in no list.

- `create_cloud_project` writes the owner's brief in the same transaction.
- `join_project` writes the joiner's brief in its finalizing step (step 3).
- Each brief records `{spaceID, projectID, title, role, archived: false}` under a key that includes the `spaceID`, so project ids from two Spaces cannot collide. It uses the existing `writeProjectBrief` field-path update, so concurrent writes do not clobber each other's briefs.
- `models4datatug.UserExt` gains these brief fields, and its JSON-contract test is updated to match.
- Archive, restore and delete update or remove the brief of every member (REQ space-project-delete-archive).

### REQ: dedicated-space-mark

`create_cloud_project` writes `dedicatedSpace: true` on the project record it creates, in the same transaction as the Space. Only this endpoint sets it, and the project record is the only place it lives. Spaces carry no dedicated marker: `GroupKind` is general, friends, event or housemates. A project without the mark, including any project in a Space created another way, never causes its Space to be deleted. This feature's builders implement this mark, the brief `archived` flag ([REQ:space-project-listing](#req-space-project-listing)) and `join_project`'s refusal of invites to deleted or archived projects (`410 project_unavailable`, with no writes). The rest of [REQ:space-project-delete-archive](#req-space-project-delete-archive) is built on the same integration branch.

### REQ: space-project-delete-archive

**Delete is postponed; archive ships** (founder, 2026-10-29: "Let's postpone delete. Archive only"). The Space-project delete below stays implemented and tested in this repo, but it is not reachable: datatug-cloud binds an archive-only lifecycle service, so a Space `delete_project` answers `503 unavailable` (datatug/datatug-cloud#64), and the app's Space-project menu offers Archive/Unarchive only (datatug-apps commit `cb9c2d1e`, revertible). Personal-project delete (`datatug/backend#127`) is unchanged. AC space-project-delete is therefore deferred: its tests run here, but no deployment exercises it.

**Owner.** Built on `integration/first-cloud-project` by the `space-project-lifecycle-lane` task. The `cloud-project-delete-archive` session specified it as its follow-up after `datatug/backend#127` and `datatug/datatug-apps#628` (founder, 2026-10-29: "Yes, hand it over"). #127 covers only personal `ext/datatug/projects/{id}`. The defaults below are lead decisions, based on that session's research at `origin/main`.

**Model.** There is no whole-project lifecycle to reuse. `SharedProjectLifecycleStore` (`facade4datatug/project_lifecycle_service.go`) archives and restores Query, Board and Card items under `project-lifecycle/*` ids, and has no `project` kind. Project-level archive and delete are new work on top of it. Delete is modelled on `markGitHubCreateClosed` (`facade4datatug/github_project_status.go:264-310`), which in one transaction removes the contact edge, the project, the locator and the admission, and decrements quota.

**Authority.** Delete and archive need the project role `owner`. For a dedicated Space, that is also the Space owner. They do not need a live paid plan: an owner whose plan has ended can still delete or archive. The endpoints are scoped by `storage=firestore`, `spaceID` and `project`.

**Archive and restore.** Archive sets the project's archived state and the `archived` flag on every member's brief. Restore clears both. The Space, its members, the role edges and pending invites stay. Access by link keeps working, but `join_project` refuses new joins while the project is archived. Archive releases no quota.

**Delete.** Delete takes a `confirmTitle` that must equal the project title. It runs in two parts.

*Transactional core*, in one transaction:

- Read `dedicatedSpace` before removing the project record.
- Remove both sides of every project–contact edge, the project's `relatedIDs` and every member's brief (`SpaceProjectBriefKey`). The contact records themselves are contactus data and stay; `delete_space` hands them to contactus' own cleanup.
- Remove the project record, its `connections`, `invites`, `quotaReservations` and `quotaSlot`. A `quotaSlot` without an admission also decrements `protectedProjectQuota.Allocated`.
- Update quota:
  - **Pro:** an owner admission releases its slot: decrement `protectedProjectQuota.Allocated` of the admission's payer and delete `projectAdmissions/{id}`. `CompleteProtectedProjectBasis` must still pass. A missing quota record or one already at zero is left as it is. An unadmitted held slot is refunded on the owner's personal account; an owner with no account has nothing to refund, while a directory failure fails the delete with `503 unavailable`, to be retried.
  - **Business:** there is no counter to change.
  - `protectedProjectUsers` is released by deleting the contact graph.
- Keep the `projectCreates/{sha(commandID)}` receipt and mark it deleted, so a replayed create returns a clear "deleted" result instead of failing `verifyReplay`.

*Resumable batch*, after the core: purge every DataTug collection in `hostedLifecycleCollections()` (`facade4datatug/hosted_project_lifecycle_registry.go:21-33`) for the project. That includes the global rows (`ext/datatug/watchChanges`, `watchScopes`, quick-search state) and per-user favorites.

- Business `queryActivity*` billing evidence is kept.
- Delete does not refuse because of retained history.

**Invites.** `join_project` refuses invites for deleted or archived projects. Delete removes the project-level `invites` with the project record. For a dedicated Space it also revokes the Space's invitus invites through the port `CloudProjectSpaceInviteRevoker`, which `contract4invitus.SpaceInviteRevoker` (`sneat-co/sneat-core-modules` v0.106.0) satisfies. While the host has not wired it, or revoking fails, delete still succeeds and reports `invitesRevokePending: true`. A project without the dedicated mark revokes nothing: the Space's other invites are not the project's.

**Space removal.**

- The project's Space is deleted only when two things hold:
  - the project carried `dedicatedSpace: true`;
  - the Space holds nothing but this project's own data and its own contactus records (`spaces/{s}/ext/contactus/contacts/{id}`) and invitus records.
- A missing mark means never delete the Space.
- `delete_space` refuses while any user but the owner remains. After the purge has finished, delete therefore removes every non-owner member of a dedicated Space (the contacts of the project's `members` and of its other current role-edge parties, captured as `deleted.memberContacts`) through the port `CloudProjectSpaceMemberRemover.RemoveSpaceMember(ctx facade.ContextWithUser, spaceID, contactID string) error`, bound to contactus' `remove_space_member` (`facade4contactus.RemoveSpaceMember`, which takes the member's Space contact). The owner's own contact is never in that list. Each removal is recorded on the receipt, so a later call removes only those left. When the port is unwired or a removal fails, the Space stays, delete still succeeds and reports `membersRemovePending: true`. Members of a Space without the dedicated mark are never removed.
- Deletion then calls Core's `delete_space` (`facade4spaceus.DeleteSpace`) through the port `CloudProjectSpaceDeleter`, so DataTug never imports Space internals. It runs only after the purge has finished and every other member is removed. When the port is unwired, or `delete_space` refuses (for example while another member is still in the Space, or a module still holds data), the Space stays, delete still succeeds and reports `spaceDeletePending: true`. A `space_delete_not_owner` refusal for a Space that no longer exists counts as done (the host adapter checks), so a lost bookkeeping write never turns into a permanent false status.
- **Another project keeps the Space.** Before any irreversible Space step (invite revoke, member removal, `delete_space`), delete runs the cleanup participant's own cheap check (`spaceHoldsLiveDataTugProjects`): any other `projects` record, any `projectAdmissions` record, or any create receipt that is not marked deleted. If one exists, the Space is treated as not dedicated for this delete: nothing is revoked, nobody is removed, nothing is deleted, and the response reports `spaceKept: true` with no Space step pending.
- Plan records live in account Spaces (`spaces/{accountId}/ext/datatug/plan/current`). A dedicated `group` Space is never an account, so deleting it cancels nothing.
- DataTug registers its `contract4spaceus.SpaceDataCleanupParticipant` for module `datatug` (`facade4spaceus.RegisterSpaceDataCleanupParticipant`, in `datatugext`). It reports empty only when `spaces/{s}/ext/datatug` holds nothing but the create receipts of projects that were deleted and fully purged: any project, admission, quota, plan, AI usage, detective or session root, query-edit evidence or Business `queryActivity*` record keeps the Space. Its delete removes only the `ext/datatug` root document; the deleted receipts stay as tombstones, so a replayed create can never re-create the project or its Space. It reads only while preparing and writes only while deleting.

**Contract (as built).** The routes of `datatug/backend#127` serve both projects. A body without `spaceID` keeps the personal path unchanged; a body with one acts on `spaces/{spaceID}/ext/datatug/projects/{project}`. The host binds the Space path with `api4datatug.RouteOptions.CloudProjectLifecycle` (`*facade4datatug.SharedProjectService`); unbound, a Space request answers `503 unavailable`. No route was added. `host4datatug.CloudProjectLifecycle()` binds all three ports (invitus revoker, contactus member remover, Core Space deleter); the host passes it to `SharedProjectService.ConfigureCloudProjectLifecycle`.

- `POST /v0/datatug/projects/archive_project?store=firestore` with `{"spaceID","project","archived":bool}`. `archived` is required (`400 archived_required`). Success is `204`. `404 not_found` for a missing project, a project not created by `create_cloud_project`, or a caller who is not a member; `403 not_owner` for a member without the project role `owner`.
- `POST /v0/datatug/projects/delete_project?store=firestore` with `{"spaceID","project","confirmTitle"}`. Success is `200 {"spaceDeleted":bool,"spaceKept":bool,"purgePending":bool,"invitesRevokePending":bool,"membersRemovePending":bool,"spaceDeletePending":bool,"resumeQueued":bool}`. Each `*Pending` flag names a step that is still left; `resumeQueued` says a server follow-up is queued for it (below). `400 confirm_title_mismatch`, `404 not_found`, `403 not_owner` as above; `409 conflict` for a project without its create receipt. Calling it again after a delete, as the same owner with the title the project had when it was deleted (`deleted.title`), resumes whatever is pending and returns the same body; anyone else gets `404`.
- Replaying `create_cloud_project` for a deleted project returns `410 project_deleted` and writes nothing.

Neither call needs a live paid plan.

**Purge mechanism (as built).** The purge collections are `hostedLifecycleCollections()` (which now includes `watchRunnerCapacity`) plus `connectionSaves`, `projectLifecycle`, `projectLifecycleReceipts` and `detectiveDemo`, with the nested families (`shippingRevisions`, `shippingApplicationBlobs`, `workActivity`) first. Session-context collections are read under the project's `sessionProjects/{sha256("firestore\x00"+project)}` namespace; every other collection under the project record and its `detectiveProjects/{scope}` root. Each read is a collection-group query ordered by document path and started at the root, so it finds rows at any depth below the root, including rows whose parent document is already gone (orphans). The read is correct whether paths compare segment by segment (Firestore; an emulator test pins it) or as strings (the in-memory test database): a row starting with `root + "/"` is in the subtree; a row starting with the root's path but continuing otherwise is a sibling (for example project `p-a` next to `p`), which sorts on either side of the subtree depending on the order and is skipped; the first row that does not start with the root's path ends the read. One read skips at most 1,000 siblings; past that the target stays pending, never done. Then come the project's `ext/datatug/watchChanges` rows (by `spaceID` and `projectID`) and fixed documents: its `watchScopes` row, its `ext/datatug/projectQuickSearch` states, every member's favorites of it, and the two private roots. Each transaction deletes at most 100 records and saves the target id as `deleted.purgeCursor` on the kept receipt. When every target is empty the receipt records `deleted.purgeDone`. Business `queryActivity*` evidence lives under the Space root, outside every target, and is kept. Nothing is refused because of retained history.

**Completing a delete.** The server finishes the work, not the client:

- One `delete_project` call runs the purge and every following step to completion, up to a 20-second deadline after the core (and at most 20,000 purge reads), which covers the common case.
- The dedicated Space's invites are revoked first, right after the dedicated mark and the live check pass, so nobody joins while the purge runs; the live check runs again before members are removed and the Space is deleted.
- Whatever is left is handed to the event-driven port `CloudProjectDeleteResumeQueue.EnqueueCloudProjectDeleteResume(ctx context.Context, spaceID, projectID string, delay time.Duration) error`. The host binds it to its Cloud Tasks delayed work, as it already does for watch changes, and its task calls `SharedProjectService.ResumeCloudProjectDelete(ctx, spaceID, projectID)`. The resume acts as the owner recorded on the receipt and enqueues itself again (one minute later) while a step it can do is left: the purge, or a pending step whose port is wired. One delete enqueues at most 10 tasks (`deleted.resumes`); a task is counted before it is queued and given back when queueing fails, so a failed enqueue uses none. There is no schedule and no polling. The host's task handler must be internal only (Cloud Tasks with its OIDC token verified, never a public route), because the resume acts as the recorded owner, and its context must carry the Sneat DB.
- While a step is pending and `resumeQueued` is false (the host has not wired the queue, or queueing failed), the client may call `delete_project` again with the same body, a bounded number of times.

The cleanup participant does not trust the purge alone: besides the first-level collections, it runs the same subtree query, from the Space's `ext/datatug` root with a limit of 1, for every purge collection, so an orphaned row anywhere under the Space keeps it.

**Receipt mark.** `projectCreates/{sha256(commandID)}` gains `deleted: {at, actorID, title, dedicatedSpace, users, memberContacts, purgeCursor, purgeDone, invitesRevoked, spaceDeleted, resumes}`. The transaction core writes it; each later step records its own flag, and a step whose record fails stops the call so the step stays pending.

Restoring after delete is out of scope.

### REQ: board-widget-from-query

"Add to dashboard" needs no new endpoint. The client builds a saved-query widget and saves it through the existing `POST /v0/datatug/boards/save_board` in the `dev` environment. A new board is sent with `ifNoneMatch`, and an existing board with `ifMatch` (`shared-project-assets` REQ api-and-atomic-save). That endpoint already validates the saved-query reference and refuses inline SQL and rows. On a `private` project, [REQ:private-owner-authority](#req-private-owner-authority) admits its owner.

### REQ: coordination

**Delete and archive.** The parallel task `cloud-project-delete-archive` (`datatug/backend#127`) adds `delete_project` and `archive_project` for personal cloud projects. Implementation rebases on it. Space-backed delete and archive are specified and built in [REQ:space-project-delete-archive](#req-space-project-delete-archive), on the same routes.

**Storage.** No new root collection is created (`firestore-approved-root-collections`). Every DataTug record this feature writes lives in one of two places:

- `spaces/{spaceID}/ext/datatug/projects/{projectID}`, holding the project fields, `connections`, `invites` and environments;
- the existing Space, contactus, invitus and Linkage records that the reused facades write.

## Acceptance Criteria

### AC: create-new-space-project

Given an authenticated Free user, when `create_cloud_project` is called with title `My first project`, then the response is `201` with `environmentID: "dev"`, and:

- a `group` Space titled `My first project` exists, with `datatug` in `Modules` and the user as owner, and the user's `spaces` map lists it;
- the project at `spaces/{spaceID}/ext/datatug/projects/{projectID}` has `access: "private"`, `connectionCatalog: "own"` and an owner role edge to the user's contact;
- the `dev` environment exists;
- the project record has `dedicatedSpace: true`;
- the owner's `users/{uid}/ext/datatug` brief lists the project with its `spaceID`, role `owner` and `archived: false`;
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

- the joiner is a Space member with the `viewer` role edge, and the joiner's brief lists the project;
- the project is `protected`;
- no owner quota is consumed, and `project_access` shows `basis: "joiner_pro"`;
- the joiner's `connection_catalog`, `all_queries` and `all_boards` reads succeed, and `save_query` is refused.

### AC: join-owner-quota

Given a Pro owner with quota left and a joiner without a plan, when the joiner joins, then quota is consumed once and `basis: "owner_quota"`. Replaying `join_project` charges nothing more. The same holds for a new Pro owner with no quota record yet: `join_eligibility` and `project_access` answer from the complete inventory without writing, and the join seeds the record. Given the owner's quota is full, `join_eligibility` returns `allowed:false`, and `join_project` returns `402` with no writes.

Given one owner-quota slot left and two joiners without a plan calling `join_project` concurrently, then exactly one joins. The other gets `402` and is not a Space member, and the quota ends exactly full. Given a reservation whose claim failed, the slot is free again for the next join.

Given a joiner whose own reservation went stale and who now holds Pro, then the join records `basis: "joiner_pro"` and the owner's quota and slot are given back. Given the owner's plan lapses, or the project is archived, between the claim and the finalize, then the joiner gets the refusal, is not a Space member, and holds no member record, role edge, brief, reservation or pending invite; the owner's quota is unchanged. Given `join_eligibility` without the invite's valid pin, then it returns the unknown-invite refusal and no `allowed` or `basis`.

Verifies, in `facade4datatug`: `TestCloudProjectJoinOnOwnerQuota`, `TestCloudProjectJoinRaceForLastSlot` and `TestCloudProjectReservationReleaseAndStaleCleanup` (`cloud_project_sharing_test.go`); `TestCloudProjectStaleOwnReservationYieldsToJoinerPro`, `TestCloudProjectRefusedFinalizeLeavesNoSpaceMember`, `TestCloudProjectUndoneJoinIsRetryable`, `TestCloudProjectEarlierClaimIsUndoneOnRefusal` and `TestCloudProjectJoinEligibilityNeedsTheInvitePin` (`cloud_project_join_races_test.go`). The real leave through contactus is verified by `TestProjectInvitesLeaveSpaceIsRealSelfRemoval` (`host4datatug/cloud_project_member_removal_test.go`) and `TestProjectInvitesAreGatedToJoinProject` (`host4datatug/project_invites_gate_test.go`).

Given a joined member whom the owner removes through Sneat's `remove_space_member`, then every DataTug gate refuses them (summary, queries, save, connection catalog, `project_access`, `ai_eligibility`, quick search), the owner's `project_access` no longer lists them, and a `join_project` replay is refused as an unknown invite. Given a join undone after its claim, then neither a later retry (after the leave succeeded and the release failed) nor a same-user request that finalized first leaves an admitted member. Given another Space member then adds the `member` role back to the removed member's contact through contactus `update_contact`, then every gate still refuses them. Given an owner-quota member is removed, then their collaborator place is free; given the same person is invited again and joins, then they count once and the project's slot stays consumed. Verifies: `TestCloudProjectMemberRemovedThroughSneatLosesDataTugAccess` and `TestCloudProjectMemberRoleRestoredByAnotherMemberGrantsNothing` (`host4datatug/cloud_project_member_removal_test.go`, real contactus), `TestCloudProjectRemovedSpaceMemberLosesEveryGate`, `TestCloudProjectUndoWindowsAdmitNoMember` and `TestCloudProjectRemovedOwnerQuotaMemberFreesTheirPlace` (`facade4datatug/cloud_project_join_races_test.go`), `TestDecideCloudJoinCountsOnlyOwnerQuotaCollaborators` (`facade4datatug/cloud_project_sharing_test.go`).

### AC: join-refused-no-side-effects

Given a Free owner and a Free joiner, when the joiner calls `join_project`, then the response is `402 plan_required`. A before-and-after snapshot of every key the facades touch shows no change: no Space member, no user link on the contact, no role edge, no quota and no access change. The invite still validates, and after the joiner gets Pro the same call succeeds.

### AC: ai-eligibility-rules

Given a project from `create_cloud_project`, then:

- its Free owner gets `aiAllowed:true`, counted on their own Free allowance;
- a Pro member gets `aiAllowed:true`, counted on the member's own plan;
- a member admitted under a Pro owner's quota is counted on the owner's plan;
- a stranger gets the existing refusal.

### AC: join-refused-for-unavailable-project

Given a pending invite whose project is then archived or deleted, when the invitee calls `join_project`, then it returns `410 project_unavailable` and writes nothing. Given the archive lands between the claim and the finalize, then the finalize refuses with `410` and the claim is undone (REQ share-and-join, Join step 4). Verifies: `TestCloudProjectJoinRefusedForUnavailableProject` (`facade4datatug/cloud_project_sharing_test.go`), `TestCloudProjectFinalizeRechecksArchived` and `TestCloudProjectRefusedFinalizeLeavesNoSpaceMember` (`facade4datatug/cloud_project_join_races_test.go`).

### AC: invite-pin-attempts-limited

Given a caller who spent 5 attempts on an invite across `join_eligibility` and `join_project`, when they call either route within 24 hours, then the answer is `429 invite_attempts_exceeded` for any pin and nothing reaches the claim. Given 4 wrong pins, the right pin still works and clears the count. Given another caller who used up their attempts, the invited friend still gets eligibility and joins. Given parallel wrong guesses, no more than 5 reach the compare.

Verifies, in `facade4datatug`: `TestCloudInviteAttempts*` (`cloud_project_invite_attempts_test.go`) and, on the Firestore emulator, `TestCloudInviteAttemptsFirestoreParallelGuesses`.

### AC: invite-gate-stamped-on-older-space

Given a dedicated project Space with no `inviteGate` and an older 4-digit invite in it, when the owner calls `create_invite`, then the Space carries `inviteGate: "datatug.project_join"`, the new invite has the gate and an 18-digit pin, `accept_personal_invite` refuses both invites with `invite_gated`, and `join_project` admits through the new one. Given a project not created for its Space, then the Space stays ungated. Given a Space gated by another product, then `create_invite` is refused. Verifies, in `host4datatug/project_invite_pin_sweep_test.go`: `TestCreateInviteGatesAnOlderProjectSpace`, `TestGateProjectSpace`.

### AC: short-pin-invites-revocable

Given pending invites with short and long pins in dedicated project Spaces, when the operator runs `invite-pin-sweep` without `--apply`, then it reports the short-pin invites, the ungated Spaces and how many pending records and reservations apply would clear, carries no pin and writes nothing, including for an already revoked invite. A short-pin invite that is no longer pending is not listed. When it runs with `--apply`, then only the short-pin invites are revoked, their pending records and abandoned reservations are gone, a slot held by one returns to the owner's quota once, ungated Spaces are stamped, the old link fails on both the public route and `join_project`, a replay of the old operation mints a working invite, and a rerun finds nothing. A run that failed after a revoke is finished by the rerun. Another product's invite or Space is reported as `foreign_gate` and left unchanged. A Space with no current owner is stamped, its invites stay pending and are reported, and the command exits non-zero. Zero project Spaces exits non-zero unless `--allow-empty`. Verifies, in `host4datatug/project_invite_pin_sweep_test.go`: `TestSweepDryRunOnlyReports`, `TestSweepApplyRevokesOnlyShortPinInvites`, `TestSweepRerunFinishesAFailedRun`, `TestSweepLeavesAnotherProductsInvites`, `TestSweepReleasesAnAbandonedReservation`, `TestSweepOutcomesAndFaults`; `TestReleaseRevokedCloudInvites` (`facade4datatug`); and the command's tests in `datatug/datatug-cloud` `cmd/invite-pin-sweep`.

### AC: invite-gated-generic-accept-refused

Given a `create_cloud_project` project, its dedicated Space carries `inviteGate: "datatug.project_join"`. When a Space member mints an invite into that Space through Sneat's public `invite_link_for_member` (or `create_invite_for_member`), then the invite is stamped with the same gate. When a Free friend claims either that invite or one from `create_invite` through `POST /v0/invites/accept_personal_invite`, then the response is `403` with a message starting `forbidden: invite_gated:`, the friend is not a Space member, and DataTug's own pending invite stays pending. When the same friend calls `join_project` on DataTug's invite, then the plan rules of REQ share-and-join decide. Verifies, in `host4datatug/project_invites_gate_test.go`: `TestPublicInviteLinkIntoProjectSpaceIsGated` mints through the real `invite_link_for_member` HTTP route and claims through the real `accept_personal_invite` route (403, no membership, DataTug's invite still pending); `TestProjectInvitesAreGatedToJoinProject` covers the `create_invite` invite at the facade level (`ClaimPersonalInvite` refused, the `AllowGate` claim admitted). `create_invite_for_member` stamping is verified by sneat-core-modules' invitus tests, and the plan decision after the gate by AC join-pro-joiner, join-owner-quota and join-refused-no-side-effects.

### AC: space-project-archive-restore

Given a Space project with a member, when the owner archives it, then both briefs carry `archived: true`, the member's reads still succeed, and quota is unchanged. Restore clears the flags. A non-owner's archive is refused. An owner whose Pro has ended can archive.

### AC: space-project-delete

Deferred: delete is postponed (see REQ space-project-delete-archive); these tests run, but no deployment reaches this path.

Given a Pro owner's `create_cloud_project` project with one member admitted under the owner's quota and one pending invite, when the owner deletes it with the matching `confirmTitle`, then the transactional core:

- removes the project record, both sides of every edge, `relatedIDs` and both briefs (the member's contact record stays with contactus);
- decrements `protectedProjectQuota.Allocated` and deletes `projectAdmissions/{id}`, with `CompleteProtectedProjectBasis` still passing;
- marks the `projectCreates` receipt deleted, so replaying the create returns "deleted".

Then the batch purges every `hostedLifecycleCollections()` row for the project at any depth, nested families and orphans included, and keeps `queryActivity*`; a purge cut short by its deadline is resumed by the server. `join_project` refuses the pending invite. The member is removed from the dedicated Space through `CloudProjectSpaceMemberRemover`. While the host has not wired that port or `CloudProjectSpaceDeleter`, the emptied Space stays, no brief points at it and the response says `spaceDeleted: false` (and `membersRemovePending: true` while the member remains). Once both are wired and `delete_space` accepts, the Space is deleted. Given a project without `dedicatedSpace: true`, or a dedicated Space that still holds another DataTug project, the Space stays in every case and none of its invites or members are touched. A wrong `confirmTitle` or a non-owner caller deletes nothing.

### AC: no-new-roots

Given the full test run of these endpoints against the in-memory database, then the root collection of every written key is in the approved-roots registry (`sneat-co/sneat-go-core` `firestorepolicy/root-collections.json`). Every DataTug-owned key is under `spaces/{spaceID}/ext/datatug/…`, or is a user's `users/{uid}/ext/datatug` index. The test lists every written key and fails on any other DataTug-owned path. Global DataTug rows under `ext/datatug/…` (the watch queue and scopes) and a user's `users/{uid}/ext/datatug/…` (favorites) are DataTug-owned keys too. Verifies: `TestCloudProjectWritesOnlyApprovedRoots` (`host4datatug/cloud_project_roots_test.go`) runs `create_cloud_project`, `save_connection`, `create_invite`, `join_project` on the owner's quota, `project_access`, archive and restore, and `delete_project` on the real contactus, invitus and Space facades, with watch, quick-search and favorites state seeded so the purge's global deletes run, and records every insert, set, update and delete.

## Out of Scope

- The web UI, the video panel and the journey end-to-end test (see `first-cloud-project-journey`).
- Hosting or proxying OVDB data. The browser runtime reads DemoDB.dev and the app's showcase assets directly.
- GitHub-store and agent-served projects.
- Migrating existing personal `ext/datatug/projects` records.

## Later

- The `pubs`, `sakila`, `adventureworks` and `employees` picks. Their pinned entries have no `browserFixture`, so they need a runtime path first.
- `remove_connection`, and arbitrary OVDB addresses. Arbitrary addresses need an unpinned-manifest runtime mode with its own security requirement.
- Creating a cloud project in an existing Space.
- A server-synced `ui_preferences` endpoint for the Overview video panel.
- Email invites, once invitus accepts a product host and template.
- Deriving a project role from the Space member role in dedicated Spaces, instead of a separate role edge.

## Open Questions

- **Owner-configured SSO joins.** A Pro owner who turns on paid SSO for a project's dedicated Space lets SSO users become Space members without `join_project`, so they skip the owner-quota charge. It is owner-initiated and out of scope for v1. Recommendation: refuse SSO on Spaces whose `inviteGate` is set, or count SSO members against the owner's quota, when SSO meets cloud projects.
- **Only dedicated project Spaces are gated.** The gate is set by `create_cloud_project` on the Space it creates. A DataTug cloud project in another, ungated Space would not be protected. Today `create_cloud_project` is the only way to create a cloud project, so none exists. Recommendation: any future path that creates a cloud project in an existing Space sets the gate or refuses.
- **Duplicate gated invites.** Observed in `TestPublicInviteLinkIntoProjectSpaceIsGated`, not pinned by an assertion: invitus' reuse lookup (the contact's invite brief by channel and inviter) appears not to match DataTug-created invites, so a member's public `invite_link_for_member` for DataTug's contact mints a second, gated invite instead of reusing it. It cannot be accepted (generic accept refuses it; `join_project` only admits invites recorded on the project), so it is a dead pending invite. Recommendation: fix the reuse lookup in invitus when convenient.
- **Unlimited pin checks in Sneat's public invite routes.** Anonymous `POST /v0/space/join_info` answers 403 for a wrong pin and 200 with the Space ID for the right one. Signed-in `POST /v0/invites/accept_personal_invite` answers 400 for a wrong pin and 403 `invite_gated` for the right one, because the gate is checked after the pin. Since sneat-core-modules v0.107.2 this is harmless for an invite into a gated Space, whose pin has 18 random digits (10^18 values). It remains open for two cases until `invite-pin-sweep --apply` has run in each deployment: a 4-digit invite minted before v0.107.2, which either route finds in at most 10,000 requests and which then passes `join_project` on the first attempt; and an invite in a Space with no gate, which either route also lets a caller claim. Ordinary ungated Sneat invites keep short pins by design, and limiting those routes belongs to `sneat-core-modules`.
- **Lapsed Pro keeps direct read.** A member whose own Pro ended keeps Space-level direct read (REQ share-and-join, step 6), accepted for v1 (founder, 2026-10-29).

---
*This document follows the https://specscore.md/feature-specification*
