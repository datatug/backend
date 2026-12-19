---
format: https://specscore.org/features-index-specification
---

# Features

Feature specifications for this project.

## Index

| Feature | Status | Description |
|---------|--------|-------------|
| [Work + Watch integration specification v1](work-watch-integration/README.md) | Implementing | Durable Watch events to accountable Work, explicitly shared Context Bags, delegated investigations and recovery evidence through the existing Coordinator/Runner. |
| [DataTug Work](datatug-work/README.md) | Unknown | One project-scoped WorkItem represents an Incident, Detective Case or operational Task. Team leads retain accountability while developers investigate and remediate using existing DataTug context and evidence tools. Optimize repeat operational use first, team adoption second, monetization third. Checks, Watches, Queries and dashboards remain artefacts. Postmortem has no implementation in this delivery. |
| [Plans and AI metering](plans-and-ai-metering/README.md) | Draft | The contract between the server side of DataTug plans and AI metering and every client that shows it: the records that hold a plan and a month's count, the endpoint that gives a client the plan and what is left, which account pays for a question, the models a payer may choose from and what each costs in questions, the refusal at a limit, the public count of Founding places and the request that starts a purchase. Fixtures in `testdata/contract/`, pinned by `CHECKSUMS`, give one example of each shape. No price, allowance, count of places or money ceiling is written here: a number is set by configuration and a client reads it from a response. |
| [Hosted incident conversation](hosted-incident-conversation/README.md) | Draft | Persist authenticated human incident conversation through the existing Incidentius event store, with actual actor/interface attribution, typed resource attachments, retry safety and bounded history. This is one reusable capability needed by the shipping investigation; it does not establish the whole demo's readiness. |
| [Shared project assets](shared-project-assets/README.md) | Draft | An authenticated owner saves a board or entity in the same Space-owned project used by incidents, checks and queries; a fresh read returns it through the real Go ProjectStore. Subsequent rights revocation makes it unavailable without leaking protected references or body. |
| [Shipping working-copy durability](shipping-working-copy/README.md) | Draft | Bounded Space-owned immutable SQLite application revisions and trusted fixture actions; source publication and execution remain separate. |
| [Hosted shipping SQL and pinned evidence](shipping-sql-evidence/README.md) | Draft | Fixed-source authorized SQL execution and durable project-shared Incident evidence using immutable native shipping revisions. |
| [Shared cloud Watch coordinator](cloud-watch-coordinator/README.md) | Draft | Shared authenticated Watch coordination over the project Firestore database, with transactional DALGO leases and durable queue wakeups. |
| [GitHub training copy contract (P1)](training-copy-github/README.md) | Draft | Draft native backend contract for GitHub training copies: closed wire, the owner's full five-field declaring reference plus `TrainingCopyOrigin`, source-versus-destination separation, a version-3 create expectation, authoritative admission, coherent snapshot/index/issuance storage and observable refusal and concurrency behaviour. This stage creates no runtime behaviour; it fixes the decisions an implementer would otherwise invent, so a later Plan and implementation can be reviewed against testable requirements. |
| [First cloud project endpoints](first-cloud-project-endpoints/README.md) | Implementing | Backend endpoints for the first DataTug Cloud project journey: create a project in a new dedicated Space in one call, add DemoDB.dev database connections to it, serve its own connection catalog, invite and admit collaborators under the founder's sharing rules, and read who has access. |

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/features-index-specification*
