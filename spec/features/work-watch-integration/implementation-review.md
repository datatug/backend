# Independent Backend implementation review — Work + Watch v1

Reviewer: Watch implementation agent, independent of the Backend implementer.
Date: 2026-10-24. Scope: Backend task-worktree `work_watch` models, facade,
trusted HTTP provider, routes, related project coordination projection, tests.
The reviewer did not modify Backend implementation files.

## Canonical context capture follow-up review

The browser acceptance audit identified the legacy Shipping context gate as a
remaining integration gap. The independent Watch reviewer and UI reviewer
reviewed `shipping_work_context.go`, the capture wiring and the optional
`workContext` audit codec. Initial source-ancestry authorization and fallback
selection findings were fixed before acceptance: ancestry reads now authorize
each current source session through a reciprocal Work binding or real private
owner, and unrelated nonmatching subject values are skipped when finding the
unique exact current canonical selection. Legacy parsing is only used for
unbound legacy records. No remaining critical/high finding was reported.

The Watch reviewer independently executed actual SQL against canonical Incident
and inherited Case bags through a copied private applied session, rejected a
rewritten same-value source head and a cleared current bag, and proved unrelated
enrichment preserves the stable private applied-manifest reference. Those tests
were retained in the owned suite. The implementer additionally executed an actual
Check, opened its retained run and verified two canonical source references;
missing current context, mismatched scope and unauthorized investigator cases
were rejected. See `evidence/backend-canonical-context-tests.txt`. This does not
claim browser acceptance; the orchestrator records that separately.

The subsequent real browser exposed a test-host composition error: the SQLite
materializer embedded only the minimal Shipping interface, hiding optional
context-scope and retained-evidence ports from production route assertions.
The integration-only adapter now embeds the concrete Detective service and
overrides only source mutation/materialization. Compile-time assertions preserve
all seven route interfaces. The actual emulator fixture test enables the adapter
and verifies context-scope, the retained-reader guard, native SQL, private-session
isolation and Bob's private-copy discovery through ordinary Session LIST. Shared
Work sessions and Alice's private copy remain absent from Bob's list. See
`evidence/backend-materializer-route-test.txt`; no production port changed.

## Findings and fixes verified

| Finding | Severity | Resolution |
| --- | --- | --- |
| Exact event/current definition version equality permanently broke history sync after cosmetic edits or reset | High | Current definition authorizes access; older immutable events use their pinned Check/version mappings; future definition versions rejected |
| Provider ignored event page cursor and silently lost evidence after first page | High | Traverses cursor pages, requests five bounded records per page, detects duplicate/cyclic pages and fails explicitly at capacity |
| Lost-response receipt recovery depended on live, unchanged remote coordinator | High | Exact local actor/operation/payload receipt checked under current project read authorization before remote calls; no network in transaction |
| Historical personal snapshot could bypass sharing consent after definition promotion | High | Immutable snapshot visibility/owner and explicit consent checked in Backend; coordinator also independently enforces snapshot visibility |
| Repeated buffered evidence reservations could commit more than detail capacity | High | Existing plus pending evidence preflight at 200; Watch/Check reference pair preflight before writes; graph contention guard retained |
| Existing Incident accepted evidence from a different mapped environment | High | Exact Incident environment check on create/link/sync |
| Nonparticipant contributor received 403 for correlated duplicate despite project read/create rights | High | Correlated result returns canonical Work without mutating item/context; current read permission remains mandatory |

Reviewed atomicity: Work, specialised Incident/Case association, context values
and provenance, links, activity, evidence, correlation and command receipts share
the local transaction. Remote calls are outside that transaction; no distributed
transaction is claimed. Repeated event imports are item/event keyed. Imported
context uses an explicit environment/identity-domain/Check/input/subject allowlist;
unsupported values are omitted. Existing linking creates another bag and retains
local enrichment. Activity/evidence projections omit actual Context Bag values.

## Independent execution

The reviewer ran:

```
wb run -- go test -overlay=/tmp/datatug-work-watch-independent-review-overlay.json ./facade4datatug -run '^TestIndependent' -count=1
wb run -- go test ./facade4datatug -run '^TestWorkWatch' -count=1
```

Both passed. The independent overlay adds a nonparticipant contributor duplicate
creation test and an original-operation replay after archival test. The latter
asserts the explicitly selected 409 archive policy and unchanged Work version.
The owned suite additionally exercised privacy/consent, historical revisions,
future-event rejection, full cursor traversal/capacity, context isolation,
environment mismatch, offline replay and interrupted-storage rollback/recovery.
These are facade fixture tests, not a Firestore-emulator or browser claim.

## Remaining medium/low decisions

- Archived items return 409 for both new correlation and replay, including when
  the original command committed. The orchestrator explicitly retained this
  policy. A user recovering a lost response after archival opens existing Work
  directly; no new mutation or duplicate occurs.
- Bridge view/history is bounded to 20 definitions and 200 total events. Overflow
  fails explicitly rather than silently truncating. Larger deployments need
  incremental per-Watch reconciliation or an expanded bounded pagination UI.
- Events are durable and excluded from runtime pruning. Operator archival and
  capacity policy remain documented follow-ups; meaningful transitions consume
  storage while unchanged polls do not.
- Shared hosting/source identity still requires explicit runtime actor and
  semantic mappings. Tests and demo credentials do not imply general hosted
  source-policy admission or real external email delivery.

No unresolved critical/high findings remain in this reviewed Backend scope.
Browser and real Firestore/native cross-service evidence belong to the separate
orchestrator acceptance receipt and were not claimed by these facade tests.
