# Repeat the Northwind order 11045 journey

Use the existing DataTug demo project and Shipping fixture; do not recreate the
scenario. The test host remains the source mutation authority. It atomically
materializes the accepted immutable hosted SQLite revision for the native
Runner fixture and writes a generation/revision/SHA receipt alongside the file.
This export exists only in the integration-tagged test host, never production.

Build the task's CLI and Backend integration host, and the current Apps
`datatug-app:build:sso-e2e` target. The Backend host build is:

```sh
GOWORK=off wb run -- go test -tags=integration -c -o /tmp/work-watch-backend.test ./api4datatug
```

Where the host needs an explicit C compiler, set `CC` and `CGO_ENABLED=1` in its
environment. Do not disable native source execution to work around compiler
availability.

The reusable [launcher](scripts/launch.py) accepts explicit binary/repository
paths and a **new** private runtime directory:

```sh
python3 spec/features/work-watch-integration/scripts/launch.py \
  --runtime /tmp/work-watch-new-run \
  --datatug /absolute/path/to/current/datatug \
  --backend-test /tmp/work-watch-backend.test \
  --demo-repo /absolute/path/to/datatug-demo-project \
  --apps-repo /absolute/path/to/datatug-apps \
  --local-owner-fixture
```

The default launcher owns clean loopback Auth/Firestore emulators, bootstrap and
configured Backend hosts, a combined Coordinator/Runner and two extra Runners.
It refuses occupied fixed service ports and an existing runtime directory. It
generates private synthetic credentials and exact mappings without printing
them. Read `receipt.json` for safe source hashes, event/run references, runner
count and sink file count; never commit `private.json`, bridge files or Auth
exports. `--use-running-emulators` explicitly preserves external emulators and
their existing records; that option does **not** establish a clean reset.

The Apps real-service browser lane owns its port-4201 static preview. From the
Apps checkout, run the existing Work lane with `DATATUG_WORK_WATCH_E2E=1`; its
integration prefix uses actual Watch and Work HTTP routes. No Work/Watch request
is intercepted. The synthetic fixture users are `alice@work.example.test` and
`bob@work.example.test`, with the existing disposable-fixture password documented
in `apps/datatug-app/e2e/work.spec.ts`. They are unrelated to production users.

Open Watch `order-11045-shared`, inspect the actual trigger, run reference,
in-app notification and email sink delivery. Inspect/edit the Incident draft,
confirm its project-sharing scope, then create it. Link the existing Case/Task
or create independent work from the same event. Delegate a snapshot-inheriting
Case to Bob and inspect My Work. Enrich child context, check that the parent is
unchanged, explicitly propose/accept selected updates, copy authorized context
to Bob's private execution session and explicitly Apply before running a Check.

Use only the existing authenticated Shipping `correct` and order-11045 `replay`
API actions to repair the accepted source. The test wrapper materializes each
accepted revision for all native Runners; do not separately edit SQLite files.
Reconcile Watch history on the Incident, observe recovery without automatic
closure, then record human resolution. Verify another recurring execution after
closure has no duplicate event, incident or notification when the condition is
unchanged. The separate personal one-shot Watch completes on its matching
transition. In connected Coordinator controls, **Monitor next occurrence**
deliberately re-enables it while preserving the last known result, so an
unchanged condition does not immediately produce a new occurrence. Baseline
reset is a separate action for an acknowledged source change.

While the launcher runs, `SIGUSR1` restarts the combined Coordinator/Runner on
its durable store; `SIGUSR2` toggles Runner 2 offline/reconnected. Read safe
receipts before and after. `SIGINT`/`SIGTERM` stop owned children and export owned
emulator state. Choose another new runtime directory for a deterministic full
reset; no existing project or unrelated process is deleted.

The versioned launcher passed syntax/help checks and was then actually started
with clean owned emulators. It produced three registered native runners, an
accepted trigger, matching hosted/native source SHA and two email sink files.
The orchestrator records the completed browser and restart journey separately;
launcher readiness alone is not browser validation.
