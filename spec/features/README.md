---
format: https://specscore.md/features-index-specification
---

# Features

Feature specifications for this project.

## Index

| Feature | Status | Description |
|---------|--------|-------------|
| [Work + Watch integration](work-watch-integration/README.md) | Implementing | Durable Watch events to accountable Work, explicitly shared Context Bags, delegated investigations and recovery evidence through the existing Coordinator/Runner. |
| [DataTug Work](datatug-work/README.md) | Draft | Canonical Incident, Detective Case and Task workspace with accountability, authorized Context Bags, relationships and activity. |
| [Plans and AI metering](plans-and-ai-metering/README.md) | Draft | The contract between the server side of DataTug plans and AI metering and every client that shows it: the records that hold a plan and a month's count, the endpoint that gives a client the plan and what is left, which account pays for a question, the models a payer may choose from and what each costs in questions, the refusal at a limit, the public count of Founding places and the request that starts a purchase. Fixtures in `testdata/contract/`, pinned by `CHECKSUMS`, give one example of each shape. No price, allowance, count of places or money ceiling is written here: a number is set by configuration and a client reads it from a response. |
| [Hosted incident conversation](hosted-incident-conversation/README.md) | Draft | Persist authenticated human incident conversation through the existing Incidentius event store, with actual actor/interface attribution, typed resource attachments, retry safety and bounded history. This is one reusable capability needed by the shipping investigation; it does not establish the whole demo's readiness. |
| [Shared project assets](shared-project-assets/README.md) | Draft | An authenticated owner saves a board or entity in the same Space-owned project used by incidents, checks and queries; a fresh read returns it through the real Go ProjectStore. Subsequent rights revocation makes it unavailable without leaking protected references or body. |
| [Shipping working-copy durability](shipping-working-copy/README.md) | Draft | Bounded Space-owned immutable SQLite application revisions and trusted fixture actions; source publication and execution remain separate. |
| [Hosted shipping SQL and pinned evidence](shipping-sql-evidence/README.md) | Draft | Fixed-source authorized SQL execution and durable project-shared Incident evidence using immutable native shipping revisions. |

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/features-index-specification*
