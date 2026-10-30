## Independent Shipping canonical-context adapter review

The Watch-lane reviewer independently reviewed the narrow Shipping capture change
and executed a separate Go overlay without editing Backend implementation files.
The adapter preserves the existing actor-private applied-session checks and
selective manifest. Genuine Work-bound native records use canonical Work bags;
legacy context maps remain unchanged and retain their gates for unbound records.

Two implementation findings were corrected before acceptance:

- Intermediate copy ancestry initially read revisions without native source
  session authorization. Traversal now validates the namespace and uses an
  actor-owned private Core service or reciprocal same-project WorkBinding before
  scoped ReadEntryRevision. Traversal is cycle-checked and bounded to 32 edges.
- The no-ancestor fallback initially rejected a differing same-subject value
  before finding the unique matching value. It now skips nonmatching candidates
  and requires exactly one complete scope/subject/value match. Explicit ancestry
  remains strict about exact current revision identity.

The reviewer independently ran four adversarial tests against real Shipping SQL
execution, genuine Work commands and native private ApplyContext:

1. Incident typed order → inherited Case → private execution copy → ApplyContext
   produces accepted SQL evidence while the legacy Case.Context map is empty.
2. Rewriting the child to a new revision with the identical order scalar rejects
   the old private copy; equality cannot relabel historical provenance current.
3. Unrelated child enrichment preserves execution and the exact AppliedManifestRef
   before/after enrichment; mutable Work audit versions cannot rebind a criterion.
4. Clearing the selected shared child bag rejects the retained historical revision.

All four passed (0.223 seconds package time, exit 0). Exact command output and
execution metadata: /tmp/datatug-work-watch-review-evidence/
shipping-canonical-independent-final.{log,json}. Test source and overlay are
/tmp/datatug-work-watch-shipping-independent_test.go and
/tmp/datatug-work-watch-shipping-independent-overlay.json.

Current reciprocal native associations, project/source scope, Case participation,
current bag membership/head and selective proof fields were reviewed. Optional
workContext audit coordinates contain IDs/versions only and are excluded from the
stable private-selection identity. Shared Work ContextSets remain non-executable.
No unresolved critical/high findings remain in this adapter's reviewed scope.
This independent run proves actual facade SQL execution, not browser or Firestore
adapter acceptance. The implementer separately retains legacy regression and
actual Check coverage; the orchestrator owns the cross-service browser receipt.
