---
format: https://specscore.org/feature-specification
---

# Work direct-SDK security boundary — 2026-10-24

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/datatug-work/evidence/firestore-rules-2026-10-24?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/datatug-work/evidence/firestore-rules-2026-10-24?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/datatug-work/evidence/firestore-rules-2026-10-24?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/datatug-work/evidence/firestore-rules-2026-10-24?op=request-change) |
Independent review ran the actual Firestore rules emulator suite against the unchanged canonical `sneat-co/sneat-firebase` source at `72eeac3c7139e6f413b36bce1adb9cdc98785fc5`. **266 tests passed; zero failures or skips.** The isolated emulator shut down successfully. The running Work browser emulator on port 8180 was not modified.

**Source Ideas:** —

The app production Firebase project is `sneat-eur3-1`. Its checked-in rules exclude the entire DataTug `detectiveProjects` and `sessionProjects` subtrees from client read grants (`firebase/firestore.rules:136–151`), before any document membership grants. The generic root grant excludes `spaces`; there is no overlapping grant to these descendants. There are no client write grants. Work uses the former namespace; native Context Bag persistence uses the latter. Server HTTP admission remains responsible for project membership, source access, roles and mutations.

The source rules SHA-256 is `9038e32d45753b5ebe62ac078743da5b0cd7eadb40b9dfedae723c8bf245d8d2`. **The deployed cloud rules revision was not independently verified.** This evidence establishes the checked-in boundary and real emulator enforcement, not a cloud deployment receipt.

## Exact operational-path checks

The appended audit tests exercise these eight concrete descendant paths, using canonical namespace hashes:

- `detectiveProjects/<hash>/workItems/work-1`
- `detectiveProjects/<hash>/workLegacyOriginals/original-1`
- `detectiveProjects/<hash>/workProposals/proposal-1`
- `detectiveProjects/<hash>/workLinks/link-1`
- `detectiveProjects/<hash>/workItems/work-1/workActivity/<version>`
- `sessionProjects/<hash>/sessionContextSessions/ws-work`
- `sessionProjects/<hash>/sessionContextBags/wb-work`
- `sessionProjects/<hash>/sessionContextEntryRevisions/revision-1`

For authenticated project member Bob and an outsider, all eight reject existing-document reads, missing-document reads, collection lists, creates, updates and deletes: **96 negative assertions**. Seeded records deliberately include both actors in `userIDs`, along with `spaceIDs`, to prove these fields cannot bypass the namespace exclusion. Bob's ordinary project metadata read succeeds as a positive control. Existing broader canonical suites also cover anonymous callers and future descendants.

## Reproduce without touching an existing emulator

Use an isolated checkout of the stated `sneat-firebase` revision. Apply [isolated-work-audit.patch](isolated-work-audit.patch) at its repository root. This changes only test configuration, the runner's test project ID, and appended assertions; it does not change `firestore.rules`. The runner refuses an occupied port and verifies its pinned emulator binary.

```sh
git apply /path/to/isolated-work-audit.patch
cd firebase
npm ci --ignore-scripts --no-audit --no-fund
JAVA_TOOL_OPTIONS='-XX:ActiveProcessorCount=2 -Xmx384m' npm exec --yes --package=node@24.12.0 -- node ./run-firestore-rules-tests.mjs
```

The executed command was wrapped by `wb run --` for resource admission. Node 24.12.0 meets the pinned Firebase packages' engine requirement. Java 21 and Firestore emulator 1.22.0 were used. Dedicated project `demo-datatug-work-rules`, port 8198, and a temporary directory kept the browser fixture and canonical repository unchanged. [result.json](result.json) records the exact test totals and limits of verification. Expected `PERMISSION_DENIED` messages accompany the negative tests.

## Open Questions

No additional questions are recorded here; the evidence limitations above remain applicable.

---
*This document follows the https://specscore.org/feature-specification*
