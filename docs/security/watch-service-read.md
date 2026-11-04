# Service Watch admission — dormant Stage A

This source increment installs trusted composition, protected-source refusal and
runner incarnation fencing. It does not install Service data-read authority,
resolve responses, native execution or the Task 7 external-daemon journey.

`CloudWatchOptions.ServiceReadAccess` and `ServiceReadMappings` are optional,
closed host configuration. Both must be supplied together, with the same actual
DB and owning project as Detective. The mappings select exact registered catalog
connections and are copied at construction. They grant no source permission.

Before a Watch query can use the existing legacy source path, Backend reads its
existing protection key in the actual admission transaction. Any present policy,
including unsupported or malformed policy, refuses. A configured mapping also
refuses: Stage A has no protected bundle/resolve path. Storage failure is never
absence, even when the optional Access service is missing.

Runner transport classifies the whole scoped enrollment from its existing valid
retained manifest, current stored catalog and protected host mapping. Any current
protection without the required mapping is unavailable. Missing mapped catalog
entries and incomplete retained evidence also refuse. Connection descriptors are
not produced in this stage; unsupported retained descriptors cannot fall back.

For a protected or mixed view, Store runner identity is the opaque SHA256 of
`["datatug-watch-store-runner/1",[space,project,environment],rawEnrollmentID,
revision,exactUTCExpiry]`. Expiry uses RFC3339Nano without truncation. The same ID
is used by returned RunnerIdentity and server Credential.ID, so registration,
claim, heartbeat, completion/replay and direct bundle access agree. The existing
Run.RunnerID pins that incarnation. Rotation or an expiry change cannot continue
its held fence. Existing runner capacity and retention limits still apply.

Every owned Store operation refreshes the raw token/incarnation and classification.
Only a detached runner copy uses the verified raw enrollment ID for existing
source/owner admission. Token lookup and future Service subjects retain that raw
ID; tokens, token hashes and private policy generations are not new wire fields.
An unprotected enrollment keeps its existing raw Store identity only after current
protection absence, no protected host mapping and valid retained classification.

Stage B still requires the published shared CLI contract, connection descriptors,
additive catalog/resolve envelope, sentinel-error captures of actually reached
Check mappings, same-transaction Core Service standing projection with empty
grants, original credential/run/lease ceilings and per-operation/output checking.
Unreached or row-derived Check mappings must refuse without fabricated rows.
Native source qualification, old-writer exclusion, truncation handling, released
worker installation and full Task 7/ST-1 acceptance remain separate obligations.
