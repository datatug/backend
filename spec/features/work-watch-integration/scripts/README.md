---
format: https://specscore.org/feature-specification
---

# Acceptance launcher scripts

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/work-watch-integration/scripts?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/work-watch-integration/scripts?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/work-watch-integration/scripts?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/work-watch-integration/scripts?op=request-change) |

`launch.py` starts the existing Northwind order 11045 Work/Watch integration in
a disposable runtime. See the [repeatable walkthrough](../demo.md) for the
required build inputs and the browser journey. It requires a freshly built
Backend integration-test binary, a DataTug CLI binary, and the Apps dependencies
with Firebase emulators installed. Source mutations occur only through the
normal authenticated hosted Shipping API; the host materializes the accepted
immutable SQLite revisions for the native SQL runners. No raw source mutation,
production credential or production project is used.

Each `--runtime` must be a new directory, and an existing runtime is refused.
The launcher also refuses to adopt processes on the fixed emulator and host
ports, writes private runtime material with mode `0600`, and captures receipts
that omit credentials and private configuration. `SIGUSR1` restarts the combined
Coordinator/Runner on its durable database, `SIGUSR2` toggles runner 2
offline/online, and `SIGINT`/`SIGTERM` export emulator state and stop only the
child processes this launcher owns.

The launcher requires the explicit `--local-owner-fixture` opt-in for its
isolated synthetic native source ownership. Its email deliveries go to the local
test sink; it does not configure a real external notification channel or run the
Watch browser UI.

## Open Questions

No additional questions are recorded here; the captured evidence records state
the exact run and its limits.

---
*This document follows the https://specscore.org/feature-specification*
