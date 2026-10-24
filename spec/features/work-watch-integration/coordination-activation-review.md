# Coordinator activation review

The final deployment review found that publishing the configured coordinator
descriptor was reachable only through trusted initialization code. The narrow
authenticated `POST /v0/datatug/work/watch-coordination` route now exposes that
existing authority method to current project assignment managers. The request
contains only canonical `spaceID` and `projectID`; endpoints, credentials,
principal IDs, noncanonical field aliases and query selectors are rejected.

The independent Watch reviewer inspected the handler, strict envelope decoder,
production registration, manual integration-host mount, role tests and actual
test log. No critical/high finding remained. The existing DALGO transaction
rechecks manager/write/project eligibility and patches only the configured public
descriptor. Bootstrap needs neither a pre-existing descriptor nor a reachable
coordinator. Ordinary Work retains its optional integration-port behavior.

Six targeted tests passed, including the real Firestore HTTP service composition
test: Bob, viewer and outsider have explicit runtime actor mappings but receive
403 without metadata changes; Alice activates from an absent descriptor, repeats
the request safely, and preserves unrelated project fields. The returned payload
contains only `configured: true`. Separate envelope tests exercise verified UID
handling and malicious/ambiguous input rejection. See
[the raw test log](evidence/backend-watch-coordination-tests.txt).

This activation route was verified through real handlers and Firestore tests.
It was added after the accepted browser workflow runtime at `165ea87` and was
not used to create that browser evidence. The final compilation receipt records
the complete source revision separately; no running accepted fixture is replaced
by this change.
