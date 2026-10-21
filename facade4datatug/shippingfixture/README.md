# Pinned shipping training application

`38a51dda/` contains exact original files from `datatug/datatug-demo-project` commit `38a51dda39d988f2d2bcf23703bd1a969d49f4a3`, paths `demo-project-1/fixtures/shipping/`. Preserve the original immutable bytes and rights manifest. Trusted Go operations implement the pinned `scripts/build-shipping-fixture.py` correction/replay semantics.

The SQLite file contains independently authored application request/attempt/event records. Existing event provenance points to original direct-file artifacts; it does not turn database event queries into log reads. Original logs are embedded immutable direct files and never persisted as database snapshots, parsed log rows or a new log index. Recovery artifact eligibility is committed only with its corresponding accepted replay.

This package does not publish an executable source or expose a log-serving route. The 2018 fixture business clock is distinct from actual server execution/audit time. Deterministic replay is supported synthetic request recovery, never a physical shipment or partner call.
