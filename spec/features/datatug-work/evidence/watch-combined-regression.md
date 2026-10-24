# Work + Watch combined regression, 2026-10-24

Real existing order11045 native demo passed on CLI PR473 be05d87a4805ff3465150839a97cd3dd95e73f18 plus published combined Core a3b525b277718f5c2e488b5756c4fc9e037011bd (module v0.79.1-0.20261023235435-a3b525b27771). Demo script is unchanged commit5d22712c2ea6a288d294576c4b76a6bd82b2e536. CLI and demo source checkouts are isolated WB datatug-work worktrees; no Watch changes were made, merged or published.

External disposable go.work maps only the Core module to that published version. Build provenance records exact CLI VCS revision, modified=false, CGO_ENABLED=1 and replacement module checksum. Host had no compiler, so uv installed ziglang0.17.0 under this directory and CC uses its `zig cc`. No system installation or sudo used.

Commands:
```
GOWORK=/tmp/datatug-work-watch-regression/go.work GOPRIVATE=github.com/datatug/datatug-core wb run -- go test ./pkg/watch ./pkg/watchdaemon ./pkg/daemon ./pkg/detective ./pkg/server/endpoints ./apps/datatugapp/commands -count=1
CC='/tmp/datatug-work-watch-regression/zig-toolchain/ziglang/zig cc' CGO_ENABLED=1 GOWORK=/tmp/datatug-work-watch-regression/go.work GOPRIVATE=github.com/datatug/datatug-core wb run -- go build -o /tmp/datatug-work-watch-regression/datatug .
PYTHONDONTWRITEBYTECODE=1 wb run -- python3 scripts/watch-shipping-integration.py --datatug /tmp/datatug-work-watch-regression/datatug --runtime /tmp/datatug-work-watch-regression/runtime --local-owner-fixture
```

The five Watch/daemon/Detective/endpoint packages passed. Commands package initially needs CGO, then its CGO run failed only five filesystem permission assumptions with host umask002. Those five exact tests passed with umask022 (commands-retest.log); no tests/source were changed. Commands full-suite output retained in commands-tests.log, including expected negative-test messages.

Actual native script PASS: three outbound runners, missing assignment false, correction alone false, replay true, one-shot completion after durable notification, unchanged-true suppression, later continuous failure, all seven local sink deliveries, coordinator restart with durable definitions and three runners. Native receipt, full receipt and cleanup are under runtime/. Owned listener38385 and SQLite were separate from Work8090/Firestore8180/Auth9099/browser4201. No real external notification channel configured. All four child PIDs (including retired coordinator) exited0; cleanup allStopped=true.

Limitations: Watch browser UI was not rerun. The candidate itself is not landed. Subsequent Core c14594e adds reviewed tests and removes an unreachable guard and was not the dependency used for this native run.

The task-local compiler was removed after completed validation to recover disk space; build provenance and the tested binary remain under the recorded runtime root. Install the recorded ziglang version again to rerun the same build command on a host without a C compiler.
