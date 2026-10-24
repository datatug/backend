# DataTug Work migration v1

The migration API adopts hosted project Incident and Detective Case metadata into canonical Work records. It never rebuilds or deletes source evidence, incident events, queries, runs, case timelines, scenario references or legacy context. New Task records require no migration.

## Run and verify

Use a verified Firebase bearer token for a current project assignment manager. Keep it in `DATATUG_BEARER_TOKEN`; do not pass it as an argument or commit it. The standard-library client below prints a plan without changing data:

```sh
python3 spec/features/datatug-work/migrate_work.py \
  --base-url https://your-api.example \
  --space SPACE --project PROJECT
```

Review `cases`, `incidents`, `relatedLinks`, `unresolvedLegacyLinks`, each source version/hash and the resulting digest. Then run the same command with `--apply --expected-digest DIGEST`. The client repeats bounded batches until `state` is `ready`. Rerunning after network failure or service restart resumes from the committed cursor. No source payload or credentials appear in the report.

Contracts:

- `GET /v0/datatug/work/migration/plan?spaceID=SPACE&projectID=PROJECT`
- `POST /v0/datatug/work/migration` with `{ "spaceID": "SPACE", "projectID": "PROJECT", "digest": "64-character-plan-digest" }`

Each POST imports at most 20 items and limits estimated writes to 4 MiB, reserving room within the provider transaction request limit. The complete project inventory is bounded by the existing 200-Case/5000-Incident limits, and all planned canonical Work slots are reserved in the first transaction so concurrent creates cannot consume pending migration capacity. One authoritative cursor, source digest, legacy mutation gate, item metadata, native Context Bag, preserved original, extension marker, relationships and audit commit together. Work record versions begin at 1; specialized evidence revisions retain their existing versions.

## Ownership and context

The current assignment manager executing each batch becomes accountable owner and canonical creator for newly adopted items. These are new accountability decisions, not reconstructed historical authorship. Original actors remain in unchanged history. Any currently authorized assignment manager may resume an interrupted migration; revoked users cannot resume or read the project through this API.

Incident creation/report dates come from their retained creation events. Resolution timestamps come from the referenced retained resolution event. Source lifecycle/status survives. Shared title/status/timestamps are stripped from the specialized persisted payload after adoption and hydrated from Work on reads.

The new native Context Bag starts empty. Legacy flat context remains intact in the specialized record and immutable original copy. Migration does not guess entity qualification, environment identity, sensitive-value classification or execution bindings. A user explicitly adds qualified values through the existing Context Bag controls. The first permitted environment initializes a Case bag; an Incident bag must use its actual authorized environment. Missing access to that environment stops the batch atomically.

Existing Case→Incident refs become deduplicated `related` links where both source records are in the same migration inventory. Multiple cases per incident and independent cases remain supported. Missing refs are preserved in historical fields and counted in `unresolvedLegacyLinks`; they do not become dangling canonical links. More than 20 historic incident refs on a Case exceeds the current hosted association limit and requires deliberate data repair. Multi-project Incident placement is rejected because the migration cannot infer one authoritative project.

## Recovery and deployment boundary

All legacy mutation transactions read the migration gate. Before the first canonical Work create, the same transaction checks this gate and inventories legacy Incident/Case records. If any legacy records need adoption, creation returns HTTP 409 with `work_migration_required`; an assignment manager must run the reviewed migration first. The rejected create commits neither a WorkItem nor a gate. If the inventory is empty, creation stages an empty `ready` gate atomically with the item, Context Bag and activity. Previously created marked canonical extensions are excluded from this inventory.

The inventory query and gate write serialize with every native legacy writer's gate read and record creation. A racing legacy create can win, requiring migration before Work creation; or the canonical create can win, after which the legacy writer retries and returns 409. Both authorities cannot commit independently. Failure in later draft, context or persistence validation rolls back the initial gate with the rest of the Work create.

While migration is in progress, legacy mutations return 409 and canonical creates continue to respect capacity reserved for the complete import. Existing `migrating` and `ready` controls are not replaced by create admission. After cutover, unmarked legacy creation/mutation returns 409 and users create work through canonical APIs. Specialized writes on marked records retain the native evidence version and canonical metadata authority.

A source edit between planning and the first POST causes 409 without writes: obtain and review a fresh plan. A failed later batch does not advance its cursor. Correct a missing environment grant, retry an authorized manager session, or recover the operational service, then repeat the same digest. Newly created canonical records are excluded from the legacy inventory. Existing migrated originals and mappings keep the digest stable across retries.

There is no destructive reset endpoint. Do not clear migration controls, originals or mapping documents to force progress. A deliberate rollback is a coordinated deployment rollback plus restoration of the operational database from a pre-migration backup; restoring only specialized metadata would create competing authorities. The cloud operational store remains authoritative for collaboration. This migration does not write project Git trees, alter Watch scheduling or enable collaborative local/Git storage without the hosted identity/persistence contract.

## Verification

`TestWorkMigrationBatchesResumeAndRetainOriginalEvidence` covers a 21-Case/1-Incident fixture, source revision drift, owner authorization, gate fencing, valid/missing links, retained originals and idempotent resume. `TestWorkMigrationHTTPStrictContractAndVerifiedActor` covers duplicate/unknown fields, exact scope, forged actor input and conflict status. `TestWorkMigrationFirestoreHTTPResumeAndPersistence` runs against an owned loopback Firestore emulator, recreates the client/service between batches and verifies real persistence and native bags.

`TestWorkFirstCreateGateEveryStorageInterruptionRollsBack` checks every inventory/read/write boundary of initial gate establishment. `TestWorkFirstCreateGateRollsBackWithDownstreamValidation` proves rejected assignment does not disable legacy creation. `TestWorkMigrationFirestoreFirstCreateSerializesWithLegacyWriter` executes the actual Work and Detective HTTP handlers against Firestore in canonical-first, legacy-first, and forced overlapping transaction schedules; it validates single authority, 409 responses, retained records, and recovery through explicit migration.
