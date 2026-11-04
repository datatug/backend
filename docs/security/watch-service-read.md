# Service Watch admission — dormant Backend foundation

This source increment adds optional trusted composition, connection descriptors,
runner incarnation fencing and a bounded Service catalog/resolve path on the
existing runner/bundle route. It does not install protected native execution in
the CLI worker or Cloud, and does not complete Task 7 or its external ST-1 journey.
No new endpoint, credential, collection, stored field, Core export or compiler is
introduced. Production hosts have to supply the optional composition explicitly.

`CloudWatchOptions.ServiceReadAccess` and `ServiceReadMappings` are closed host
configuration. Both must be supplied together, with the same actual DB and owning
project as Detective. Exact catalog mappings are copied at construction. Offered
connection descriptors are routing metadata, not enrollment eligibility or read
permission. Selection/admission joins current catalog/native identity and the
paired exact protection capsule using the existing owning ports.

Before any legacy Watch query is selected, the existing protection guard reads
its exact saved catalog connection's protection key in the current transaction.
Presence, malformed protection or storage failure cannot become legacy absence.
A mapped protected connection accepts only the saved structured TugQL profile;
opaque SQL, federation and alternate targets refuse before native dispatch.
Unmapped protected queries refuse even with the optional Access service absent.
Proven unprotected legacy bundles keep their existing bytes and source behavior.

Runner transport classifies only its SELECTED immutable enrollment descriptors.
The existing shipping descriptor retains its exact native catalog identity;
`kind:"connection"` reuses the published CLI descriptor constructor/hash. A
retained connection descriptor requires current mapping, catalog/native binding
and paired protection. Missing mappings never downgrade a selected protected
view to raw identity. Unselected connections and mappings cannot change a proven
legacy runner's identity. Closed demo/OVDB descriptors remain non-catalog forms.
Existing enrollment/source history stays in its existing private manifests.
An enrollment created before manifests existed (2026-10-24..29) has none; it
is classified from its own source hashes and may only run as legacy. A hash of
any current project connection, or a native source that is currently protected
or mapped, refuses it, so such a runner must re-enroll to use a protected
source. With no control plane it keeps working unchanged.

The owner's current run admission (`detectiveExecutionAccess`: run rights and
environment) gates every bundle, protected or legacy. A protected query skips
only legacy source selection; it never skips the owner's run rights.

For a protected or mixed view, the Store identity remains the opaque SHA256 of
`["datatug-watch-store-runner/1",[space,project,environment],rawEnrollmentID,
revision,exactUTCExpiry]`. Expiry is RFC3339Nano without truncation. The SAME ID
binds returned RunnerIdentity and server Credential.ID across registration,
claim, heartbeat, completion/replay and bundle access. Run.RunnerID pins the
incarnation; rotation or an expiry change cannot continue its held fence. Only
a detached private admission copy uses the verified raw ID. Existing capacity
and retention limits remain. No token, token hash or private generation is added
to transport. Core Service subjects use the authenticated raw enrollment ID.

The existing POST runner/bundle accepts optional `serviceRead`, using the
published closed `watch-service-read/1` request codec. A catalog request returns
the immutable bundle and, for protected connection sources, a bootstrap with
opaque descriptor IDs. Bootstrap has no Resolution, baseline or read authority.
An old/missing contract cannot obtain a runnable protected bundle. A catalog
request for a proven legacy bundle retains the plain legacy envelope.

Resolve reauthenticates the same enrollment/incarnation and reads the accepted
bundle and current source in the existing Store.WithClaim read transaction. It
invokes unchanged Core EvaluateCheck with an error-only capture runner, discards
the CheckRun and never supplies fake successful rows or rewrites OnUnavailable.
Only actually reached mapped parameter variants can match. Request.Parameters
is comparison input: shared default/type normalization is applied independently
to captured and requested parameters. Core's operation RequestFor digest remains
separate from the complete canonical Watch intent binding. The capture's private
Core-compatible run identifier is not a persisted execution or attestation.

Default-block query1 prevents query2 from being captured. A later repeated variant
is eligible only if the accepted policy (for example `warn`) lets the unchanged
engine reach it. Nested Check mappings before the first block may match; later
nested or row-derived invocations without actual prior rows refuse. This is a
bounded first source phase, not general Check iteration or proof of worker execution.

The private resolver constructs ONLY the configured realm's verified Service
subject and calls existing Core ProjectExactRead on the fresh paired snapshot.
Grants is always an explicit empty slice; User grants and requester/owner identity
never enter Service authority. Enrollment alone supplies no standing baseline.
The public result contains positive exact read authority only, without private
policy generations, mandatory deny inventory or decision authority.

Original Claim.Deadline and the authenticated incarnation's original ExpiresAt
bound runCeiling. ValidUntil additionally caps current LeaseUntil and serverTime
plus ten seconds. Heartbeat cannot increase the original ceiling. Context/time
is checked inside projection and after WithClaim returns; outer errors, canceled
contexts, late results and missing callbacks discard the entire response.
Read retries cannot reuse a previous callback's output or transaction cache.
These unit boundaries are not a claim of atomic native commit fencing or instant
remote revocation of an already issued short lease.

Remaining integration/qualification includes the released worker's independent
intent/full native-fingerprint comparison, per-operation/page/output fresh resolve,
Core's common secured StructuredReadSource path with local-owner=false, accurate
100-row/262144-byte hasMore/truncation handling, Cloud composition and current
native source qualification. Native credential custody, exclusion of older
writers/readers, real external-daemon execution and the complete Task 7/ST-1
acceptance journey remain separate requirements. No production activation or
complete source-isolation proof follows from these Backend unit tests.
