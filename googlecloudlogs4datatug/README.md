# Personal Cloud Logging storage adapters

`Registry` and `Operations` use the existing DALgo Firestore database. A grant
reserves its Google `(OAuthProject, Subject)` globally until `FinishCleanup`
commits a credential-free terminal outcome. Retired grants stay available by ID
for that outcome, while the user's list index retains at most 100 active or
revoking grants and removes each retired ID. No log entries or query results are
stored here.

Operation lease deadlines are advisory diagnostics. They never release a lease
or allow a second revocation attempt: a provider call may ignore cancellation
or be paused past its deadline. If a process dies before releasing a lease or
recording revocation, `CleanupPending` keeps retrying, but the subject remains
reserved and cleanup cannot finish by itself.

Cleanup sweeps advance a durable cursor before each bounded grant attempt.
An orphan lease can delay its own attempt for at most one query timeout; later
grants are selected on subsequent attempts or sweeps. A sweep reports failures
while continuing to attempt other grants when its caller's deadline permits.

Recovery requires a separate administrative `Operations` instance created with
`NewRecoveryOperations`. Its `QuiescenceVerifier` must authenticate the operator
and verify evidence that **every** process capable of work for the grant
generation has stopped and cannot resume, including any stalled revocation
worker. Only then may `ReconcileQuiesced` clear orphan leases and an uncertain
revocation owner; the normal `Cleanup` path can retry under its closed fence.
Recovery first reads the operation version, verifies the evidence, and atomically
rejects a changed version so a delayed verifier cannot clear a new revoker.
Elapsed time or a missing heartbeat is insufficient evidence. The verifier,
operator authority, and production host wiring are outside this package.
