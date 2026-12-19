---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Plans and AI metering

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/datatug/backend/spec/features/plans-and-ai-metering?op=explore) | [Edit](https://specscore.studio/app/github.com/datatug/backend/spec/features/plans-and-ai-metering?op=edit) | [Ask question](https://specscore.studio/app/github.com/datatug/backend/spec/features/plans-and-ai-metering?op=ask) | [Request change](https://specscore.studio/app/github.com/datatug/backend/spec/features/plans-and-ai-metering?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

The contract between the server side of DataTug plans and AI metering and every client that shows it: the records that hold a plan and a month's count, the endpoint that gives a client the plan and what is left, which account pays for a question, the models a payer may choose from and what each costs in questions, the refusal at a limit, the public count of Founding places and the request that starts a purchase. Fixtures in `testdata/contract/`, pinned by `CHECKSUMS`, give one example of each shape. No price, allowance, count of places or money ceiling is written here: a number is set by configuration and a client reads it from a response.

## Problem

A client (the web app, the CLI) has to show three things: which plan an account is on, how many AI questions are left this month, and, at a limit, why a question was refused and what the person can do. It must do so without asking the server team a question and without guessing a number. Without one written contract, each client reads the records its own way, computes `left` its own way, and parses a refusal sentence. A client that copies a number into its code is wrong the day the number changes.

This page fixes the shapes. The fixtures are copied into each client's repository together with `CHECKSUMS` and the test `contract4datatug/contract_test.go` of this repository, which is standard-library only and reads nothing but the fixtures; each copy is checked against the same digests, so a copy cannot drift unnoticed. The layout a copy needs is in [REQ:fixtures](#req-fixtures).

### Current implementation availability

The initial server implementation of `GET /v0/datatug/plan` serves the signed-in caller's **personal Free or Pro account only**. Its `accounts` list contains exactly that one proven personal account, and `payer` is `personal`. An explicit `account` other than that account receives the same non-disclosing 403 `not_a_member` answer whether it exists or not. A `project` hint cannot select or charge another account in this implementation. The account must be provisioned and the caller's ownership proved by the host; an unavailable or missing personal account produces the 503 `upstream` answer, not an invented Free account.

Organisation selection, shared pools, additional paid tiers and their checkout flows below describe the wider version-1 wire contract and compatibility fixtures for future work. They are not available in this initial endpoint or purchase flow. The original fixtures remain valid examples of the version-1 shapes, not evidence that every example can be produced by this deployed slice. No client should offer an unavailable tier or infer its availability from a fixture.

## Behavior

### Words used

- **Account**: the thing that holds a plan. An account is a Sneat space, and `accountId` is the ID of that space. A **personal account** is a person's personal space. An **organisation account** is a space of type `company`. Membership and roles are the space's own; this contract stores no owner or member list.
- **Plan**: one of `free`, `pro`, `team`, `business`, `company`, `enterprise`. A personal account is on `free` or `pro`. An organisation account is on `team`, `business` or `company`, or on `free` once its plan has ended. `enterprise` is reserved; it is not sold through checkout. A client must show a plan it does not know by its name and must not fail on it.
- **Question**: what the allowance counts, defined in [REQ:question](#req-question). Every count of questions (`used`, `questions`, `limit`, `left`, `aiQuestions`, `aiExtraQuestions`, and a model's `weight`) is a whole number.
- **Payer**: the account whose allowance a question is counted against.
- **Buyer**: the signed-in person who pays for a plan.
- **Place**: one of the limited places of the Founding offer ([REQ:offer-endpoint](#req-offer-endpoint)).
- **Model**: one of the AI models a payer may ask, listed in `ai.models` ([REQ:models](#req-models)). Each has an opaque `id`, a `class` and a `weight`.
- **Own key or own endpoint**: an AI key, or the address of an AI endpoint, that the person supplies. The client calls it itself, from the person's machine or browser. The key and the address are never sent to this server and never stored by it, so a question answered this way never reaches the server and is never counted or limited. Every refusal says so.
- **UTC**: every instant is an RFC 3339 timestamp in UTC, and every month and day boundary is a UTC one. In a stored document the writer uses the data store's own timestamp type; a reader accepts that or an RFC 3339 string.

Any field a client does not know is ignored, and any enum value a client does not know is treated as the safest reading named below: an unknown `plan` is shown by name, an unknown `status` is treated as `none` ([REQ:status-meaning](#req-status-meaning)), an unknown `blocked` or `reason` is treated as "no question can be asked now" and the response's own sentence is shown.

### Records

The two client-readable documents below are written by the server only. The plan changes on a money event (rare); the count changes on a question admission; they are separate so the two writers never contend. The per-call admission references in [REQ:question](#req-question) are internal accounting state, not fields that clients read from these documents.

#### REQ: plan-record

The plan of an account is the document `spaces/{accountId}/ext/datatug/plan/current`, of version 1:

| Field | Type | Meaning |
|---|---|---|
| `v` | number | `1`. A reader that meets another value treats the account as Free. |
| `plan` | string | The plan the record states. |
| `status` | string | `none`, `active`, `trialing`, `past_due`, `ended`. |
| `period` | string | `none`, `month`, `year`: what the account pays for. This is the billing period only; the AI count is always per calendar month ([REQ:usage-record](#req-usage-record)). |
| `paidUntil` | timestamp, optional | The end of the last period that was paid for. Set from a paid invoice only; it never moves on because a new period began unpaid. |
| `endsAt` | timestamp, optional | Present when a cancellation is scheduled: the plan ends then. |
| `endedReason` | string, optional | `canceled`, `unpaid`, `refunded`, `paused`. Present only when `status` is `ended`. |
| `founding` | boolean | The subscription carries the Founding discount. |
| `limits` | object | Absent when `plan` is `free`. See below. |
| `limits.contributors` | number | The cap on contributors. |
| `limits.projectGuests` | number | People besides the owner in each project of a personal account. |
| `limits.projectContributors` | number, optional | Contributors in each project, including its owner. Additive to `projectGuests`, whose existing meaning is unchanged. A personal Pro grant may carry this field; a client that does not know it ignores it. |
| `limits.protectedProjects` | number, optional | Maximum invite-only protected projects. Free is `0`; personal Pro is supplied by reviewed configuration. Absent in an older Pro record means the server resolves the complete pair from that configuration. |
| `limits.protectedProjectUsers` | number, optional | Maximum authenticated users per protected project, including its owner. It is paired with `protectedProjects`; a partial or invalid stored pair is refused. A complete valid historical Pro pair remains authoritative when current configuration later changes. |
| `limits.aiQuestions` | number | Included AI questions per calendar month. `0` means none, never "no limit". |
| `limits.aiModelClasses` | array of string | The model classes the plan includes: `fast` and `standard`. Others may be added, and a client tolerates an unknown class. A client offers only the models that `ai.models` lists ([REQ:models](#req-models)). |
| `limits.aiPaysFor` | string | `owner` (the allowance is the owner's alone) or `contributors` (one pool for the contributors of the organisation). |
| `aiExtraQuestions` | number | Extra capacity on top of `limits.aiQuestions`. |
| `updatedAt` | timestamp | |

The record holds no payment-provider identifier, no amount, no email and no member list. A missing document, or `plan: free`, is the Free plan. The Free numbers are configuration: a reader takes them from `ai` and `limits` of the endpoint ([REQ:plan-endpoint-response](#req-plan-endpoint-response)), never from a constant and never from a document.

The current personal Pro catalogue grants five protected projects and five authenticated users per protected project, including the owner; Free grants zero of each. The older `contributors`, `projectGuests` and `projectContributors` fields remain readable for compatibility; they do not define the protected-project quota. Private projects are owner-only and public projects have no project-count or editing-user cap. For a project created by `create_cloud_project` ([`first-cloud-project-endpoints`](../first-cloud-project-endpoints/README.md)), `protectedProjectUsers` counts the owner and only the collaborators admitted under the owner's plan; a collaborator who joined on their own current paid plan is not counted, and such a project counts toward `protectedProjects` only once its first collaborator is admitted under the owner's plan. These plan fields describe entitlements; project access and membership enforcement are separate server work.

Fixtures: `plan-record-pro-active.json`, `plan-record-pro-project-contributors.json`, `plan-record-pro-protected.json`, `plan-record-team-cancel-scheduled.json`, `plan-record-pro-past-due.json`, `plan-record-ended-refunded.json`.

#### REQ: usage-record

The count of an account for one month is the document `spaces/{accountId}/ext/datatug/aiUsage/{periodId}`, where `periodId` is `YYYY-MM` of the UTC month, of version 1:

| Field | Type | Meaning |
|---|---|---|
| `v` | number | `1` |
| `periodId` | string | |
| `used` | number | Weighted use admitted in this UTC month ([REQ:models](#req-models)); a later positive weight difference can be admitted in a month after the question began. |
| `questions` | number | Questions whose first call was admitted in this UTC month, unweighted; later calls do not add another question. |
| `byMember` | map of user ID to number | Weighted use per member of an organisation, like `used`. Optional: a reader tolerates its absence. |
| `capped` | boolean, optional | True when the server has stopped included AI for this account for the rest of the month because of what the questions cost. A reader treats it as nothing left. |
| `resetsAt` | timestamp | The first instant of the next UTC month. |
| `updatedAt` | timestamp | |

`left` is defined as `capped ? 0 : max(0, limits.aiQuestions + aiExtraQuestions - used)`, with a missing count document meaning `used: 0`; a client takes `left` from the endpoint ([REQ:plan-endpoint-response](#req-plan-endpoint-response)) and does not compute it. The count starts again at the first instant of each UTC month, for every plan and every billing period; no job runs, a new document simply begins at 0. A change of plan moves no counter: `used` stays, and the new limit applies at once.

For a personal Free account, the included question limit is runtime configuration with separate values for the UTC month of the person's **first admitted** hosted question and later UTC months. The meter records that month once, even if the first admission occurs while the person is on Pro; a refused or merely observed call does not start it. An empty marker means no question has yet been admitted and the first-month value still applies. The endpoint reads the same server-only marker by product, person and proved personal account before reporting a Free limit; if the marker cannot be read or is invalid, it answers 503. Neither account creation time nor the browser's calendar selects the allowance.

Fixtures: `ai-usage-record.json`, `ai-usage-record-capped.json`.

#### REQ: test-record

A purchase made in the provider's test mode never writes `plan/current` in production. It writes the same fields to `spaces/{accountId}/ext/datatug/plan/test`, a shadow record. The server's meter and the endpoint never read it, and a client must not read it either: it exists so that a test purchase can be looked at.

#### REQ: who-may-read

Every member listed in the space's `userIDs` may read the two records of the account through the space's existing reading rule. On a personal account that is the owner alone. A person who works in a project without being a member of the account's space cannot read that account's records and does not need to: [REQ:payer-rules](#req-payer-rules) decides who pays, and the plan endpoint called without `account` names that account.

#### REQ: direct-readers

A client may listen to the two documents for live updates, but must use them only to notice a change, except as item 4 allows:

1. Call `GET /v0/datatug/plan` first, again whenever the account in view changes, and again at `ai.resetsAt`.
2. Then it may listen to `plan/current` and to `aiUsage/{ai.periodId}` of that account. The month in the document ID comes from the server's `ai.periodId`, never from the browser's clock.
3. When a document changes, call the endpoint again and show what it says. The server applies a rule the documents do not show ([REQ:stale-rule](#req-stale-rule)), and the endpoint also reports the day ceiling, an exhausted free budget and a sign-in that is not trusted as `ai.blocked`; a screen built from the documents alone can show a plan and a number the server will refuse.
4. The endpoint carries neither `endsAt` nor `endedReason`. A client that wants to show a scheduled cancellation or why a plan ended may read those two fields from `plan/current` of the account that pays, and shows nothing about them when it cannot read the document.

#### REQ: stale-rule

A plan holds only while it is paid for. The server treats a record as Free at or after `paidUntil` plus an explicitly configured nonnegative grace. Both grace values may be zero; `past_due` grace may equal or exceed the `active`/`trialing` grace. DataTug strict paid-through configuration uses zero for both: a payment retry while the already-paid period remains open does not end that period, but no retry grants time beyond its paid end. An ended record or an effective `endsAt` denies paid access even when `paidUntil` is later. Personal Free fallback is not permission to use hosted AI on an affected project whose paid plan has ended; that project admission is checked separately. A paying `status` with no `paidUntil` is Free. The endpoint reports the result as `effectivePlan` ([REQ:plan-endpoint-response](#req-plan-endpoint-response)); a client shows `effectivePlan` and the effective `limits`, and never recomputes the grace.

For a paid shared project, the project's current sponsor plan controls DataTug initiated AI use by every current project reader, including a reader who cannot edit. `GET /v0/datatug/projects/ai_eligibility` returns `{ "aiAllowed": true }` only after the authenticated caller's current linked-project read access, immutable project admission, current sponsor identity and current paid plan are proved. A confirmed ended or paid-through plan returns 200 with `{ "aiAllowed": false, "reason": "plan_ended" }`. An unproved plan, unavailable authority or failed read returns an error and must fail closed for hosted shared-project AI; it must not be shown as confirmed expiry. The endpoint accepts only a canonical Firestore project locator. For registered GitHub projects, the authenticated capabilities response includes the same `projectAI` object only after the existing route proves current GitHub repository read access for that caller. Neither response grants project writes, and neither uses the reader's own-key setting to bypass an ended shared-project sponsor plan. Standalone Free/private/local use and public GitHub projects without a paid shared-project admission keep their existing personal own-key behavior.

Fixture: `plan-response-stale.json` (the record says `pro` and `past_due`; the plan in force is `free`).

#### REQ: fail-towards-free

A plan record that cannot be read, a version the server does not know, a status nobody mapped, or a missing number gives the person the Free allowance or a clear refusal, never an unlimited one: an unreadable plan record is not a refusal, the person gets Free. Where the count cannot be read or written, or a money counter cannot be read, or the caller's personal account cannot be found, the server answers 503 with `error.code` `upstream` and sends nothing to a model ([REQ:refusal-body](#req-refusal-body)).

### What a provider's state means for the record

#### REQ: state-table

The record follows the state of the subscription at the payment provider through one pure function of plain facts. The facts are:

| Fact | Type | Meaning |
|---|---|---|
| `accountKind` | `personal` or `organisation` | The kind of the account the subscription belongs to. |
| `tier` | string | The tier of the current price: `pro`, `team`, `business`, `company`; empty when the price is not one the catalogue knows. |
| `period` | `month` or `year` | The billing interval. |
| `providerStatus` | string | The provider's subscription status: `active`, `trialing`, `past_due`, `unpaid`, `canceled`, `paused`, `incomplete`, `incomplete_expired`. A value outside this list is refused. |
| `paidUntil` | timestamp, optional | The end of the last paid period. |
| `endsAt` | timestamp, optional | A scheduled cancellation. |
| `lastInvoiceRefundedInFull` | boolean | Whether the last paid invoice was refunded in full. |
| `terminalFullRefund` | boolean, optional | Durable proof that the current source subscription was fully refunded. Once true, a later paid invoice on that subscription does not restore Pro. The accepted effect and its owner are verified in one transaction before applying it. |
| `refundedAt` | timestamp, optional | When. The function ignores it: it decides no row and no field of a record. |
| `firstPaidAt` | timestamp, optional | The time of the first payment. The function ignores it as well; absent when the subscription was never paid. |
| `founding` | boolean | The Founding discount is on the subscription. |
| `grants` | object | The limits the plan allows: legacy `contributors`, `projectGuests`, optional `projectContributors`, paired optional `protectedProjects` and `protectedProjectUsers`, `aiQuestions`, `aiModelClasses`, `aiPaysFor`, as in `limits` of [REQ:plan-record](#req-plan-record). |

It has three outcomes: write a record; leave the record as it is; refuse, with a reason, and leave the record as it is. A refusal is also reported to the operator, which this contract does not describe. `refundedAt` and `firstPaidAt` are passed so that a caller hands over what it read; no outcome depends on them. The outcomes are:

| At the provider | Outcome | `status` | `plan` | AI |
|---|---|---|---|---|
| `active`, last invoice paid | write | `active` | the paid tier | the plan's allowance |
| `active` with a cancellation scheduled | write | `active`, `endsAt` set | the paid tier | the plan's allowance until `endsAt` |
| `trialing` | write | `trialing` | the paid tier | the plan's allowance |
| `past_due` | write | `past_due`, `paidUntil` unchanged | the paid tier | the plan's allowance until the grace of [REQ:stale-rule](#req-stale-rule) ends, then Free |
| `unpaid` | write | `ended`, `endedReason: unpaid` | `free` | Free |
| `canceled`, last paid invoice not refunded in full | write | `ended`, `endedReason: canceled` | `free` | Free |
| `canceled`, last paid invoice refunded in full | write | `ended`, `endedReason: refunded` | `free` | Free |
| `paused` | write | `ended`, `endedReason: paused` | `free` | Free |
| `incomplete`, `incomplete_expired` | leave | | | no change (never paid) |
| `active`, `trialing` or `past_due` and the last paid invoice refunded in full, or a latched `terminalFullRefund` | write | `ended`, `endedReason: refunded` | `free` | Free immediately |
| `tier` does not fit `accountKind` (a tier for organisations on a personal account, or the reverse) | refuse, reason `tier_not_for_account` | | | no change |
| `tier` empty | refuse, reason `unknown_tier` | | | no change |
| `providerStatus` is none of the eight listed | refuse, reason `unknown_status` | | | no change: nothing is written from a status nobody mapped; a record that exists holds only as long as [REQ:stale-rule](#req-stale-rule) lets it |

The rows can overlap (an ending status with a tier that does not fit; `incomplete` with an empty tier). The function applies them in this order, and the first that matches decides:

1. A personal Pro subscription with latched `terminalFullRefund` in a mapped paid or ended provider status: write Free/ended/refunded, regardless of a later invoice.
2. `providerStatus` is `unpaid`, `canceled` or `paused`: write the ended record, whatever the tier. Without a terminal latch, the reason is `refunded` only for `canceled` with the last paid invoice refunded in full; `unpaid` and `paused` keep their own reason.
3. `providerStatus` is `incomplete` or `incomplete_expired`: leave.
4. `tier` is empty: refuse, `unknown_tier`.
5. `tier` does not fit `accountKind`: refuse, `tier_not_for_account`.
6. `providerStatus` is `active`, `trialing` or `past_due` and `lastInvoiceRefundedInFull` is true: write Free/ended/refunded.
7. `providerStatus` is `active`, `trialing` or `past_due`: write.
8. Any other `providerStatus`: refuse, reason `unknown_status`.

A complete full refund ends Pro access immediately, even if the provider still reports an active subscription. A partial or unproved refund does not. The terminal latch retains this result through later subscription snapshots. This public mapping does not cancel a provider subscription or discharge money liabilities.

A written record, in every row: `v` is `1`; `plan`, `status`, `period`, `paidUntil` (when the fact is present), `founding` and `limits` are as in the table; `limits` is the `grants` fact. `endsAt` is written when present in the facts of a non-ended record, and never on an ended record. An ended record has `plan: free`, `period: none`, `founding: false` and no `limits`, and carries `endedReason` and the `paidUntil` of the facts when present. The function does not set `updatedAt` or `aiExtraQuestions`: the writer stamps the first and keeps the second.

Two things are neither facts nor rows of the function: a dispute opened against a payment changes no record (the operator is told and decides), and a second subscription paid for an account that already has one changes no record either. The caller handles both before it calls the function.

Fixture: `state-table.json`: an object with a `cases` array; each case has `name`, `facts`, `outcome` (`write`, `leave` or `refuse`), and for `write` the written `record` (without `updatedAt` and `aiExtraQuestions`), for `refuse` the `reason`. There is a case for each row and for each overlap above (an unmapped status, a refund with an empty tier, an `unpaid` subscription refunded in full, an ended organisation), plus scheduled cancellation on `past_due`, an ended record with an obsolete `endsAt` fact, and a paying status without `paidUntil`. Some `grants` carry two model classes and one carries one. One test per case.

### What a status means for the person

#### REQ: status-meaning

The `status` of the endpoint answer (and of the record) tells a client what to say. The plan in force is always `effectivePlan` and the limits are `limits`; a client never shows a plan the server does not apply.

| `status` | What the client shows | What the person can do |
|---|---|---|
| `none` | The plan in force, Free. | Choose a plan at `upgradeUrl`, where `canUpgrade` is `true`. |
| `active` | `effectivePlan`. When `plan/current` carries `endsAt` ([REQ:direct-readers](#req-direct-readers)), that the plan ends then. | Manage the subscription at `manageUrl` when it is present. |
| `trialing` | As `active`. | As `active`. |
| `past_due` | `effectivePlan`, and that the last payment failed. The plan still holds until the grace of [REQ:stale-rule](#req-stale-rule) ends; after it `effectivePlan` is `free` and the client shows that. | Fix the payment at `manageUrl` when it is present. |
| `ended` | Free. That the plan ended; when `plan/current` carries `endedReason`, why. | Choose a plan at `upgradeUrl`. |
| any other value | `effectivePlan`, and nothing about payment. | As `none`. |

Fixtures: `plan-response-ended.json` (`ended`), `plan-response-stale.json` (`past_due`, no longer in force), `plan-response-pro.json` (`active`).

### The endpoint a client reads

#### REQ: plan-endpoint-request

`GET /v0/datatug/plan`, on the API base the client is configured with ([REQ:ai-calls](#req-ai-calls)), answers for the account that would pay for the caller's next question, in the context the caller gives. It is called with a Firebase ID token, or with a DataTug CLI sign-in that holds the scope `datatug:projects:read`, as `Authorization: Bearer <token>`. A missing, expired or wrongly scoped credential answers 401. The contract gives a 401 no body: a client reads any 401, here and on every `/v0/ai/*` call, as "sign in again" and depends on nothing in its body.

In the initial personal Free/Pro implementation, an injected host authenticator must verify the credential and return the caller; this route does not interpret a bearer string as proof. The host's production verifier and personal-account provisioner are separate deployment dependencies. Until they are bound, the route returns 503 instead of reporting a plan.
All answers from this authenticated route, including refusals, carry `Cache-Control: no-store`.

Optional query parameters:

- `project=<cloud project ID>` has the meaning of `X-AI-Project` ([REQ:ai-headers](#req-ai-headers)): one the caller has no right to is ignored, and never answered with an error.
- `account=<accountId>` is checked. An `account` the caller is not a member of answers 403, whatever the reason (it does not exist, or the caller is not a member): the body is `{"error": {"code": "not_a_member", "message": "..."}}`. The same answer, for the same reason, hides whether an account exists.

For the initial personal-only implementation, only the proved personal account ID is accepted as `account`; any other value gets that 403 without reading the named account. A `project` value never selects another payer in this slice.

A client passes `account` only with an `accountId` taken from `accounts` of an earlier answer. In a project of an account it is not a member of, it passes `project` or nothing. The answer is always for the account that would pay under [REQ:payer-rules](#req-payer-rules), so its `accountId` may differ from the `account` asked for: the client shows the account the answer names.

When the server cannot read the count, the answer is 503 with the `upstream` body of [REQ:refusal-body](#req-refusal-body); a client then shows no number and says so.

A client that meets a `v` other than 1 in the answer shows no number, says that the app is out of date and that the person's own key still works; its AI calls still work, and at a refusal it shows `error.message`.

Fixture: `plan-error-not-a-member.json`.

#### REQ: plan-endpoint-response

The answer is 200 and one JSON object of version 1. Every field below is always present unless it says otherwise.

| Field | Type | Meaning |
|---|---|---|
| `v` | number | `1`. |
| `payer` | string | `personal` or `organisation`: the kind of the account that would pay. |
| `accountId` | string | The account that would pay. |
| `accountTitle` | string | Its title: the person's name, or the organisation's. |
| `role` | string | The caller's role in that account (`owner`, `admin`, `creator`, `contributor`, `member`, or another a client does not know). |
| `plan` | string | The plan the record states (`free` when there is no record). |
| `effectivePlan` | string | The plan the server applies now. It differs from `plan` only under [REQ:stale-rule](#req-stale-rule). |
| `status` | string | As in the record; `none` when there is no record. |
| `period` | string | As in the record; `none` when there is no record. |
| `paidUntil` | timestamp, optional | As in the record, when there is one. |
| `founding` | boolean | |
| `limits` | object | Always present, unlike the record. It holds the effective limits: the Free ones for a Free or stale account. Same fields as `limits` of [REQ:plan-record](#req-plan-record). |
| `ai` | object | The AI allowance. See below. |
| `ownKeyWorks` | boolean | `true`: the person's own key works for this personal plan response whatever else is true. A client says so at every personal-plan limit. A paid shared project's separate `projectAI` eligibility can deny DataTug initiated AI for that project after its sponsor plan ends. |
| `canUpgrade` | boolean | `false` for a member of an organisation who is not its owner or admin: the client then says to ask an admin of `accountTitle`. |
| `upgradeUrl` | string | Where to get a plan. A host setting. |
| `manageUrl` | string, optional | Where to manage the subscription (the payment provider's portal sign-in link). Present only for the owner or an admin of an account with a subscription. A host setting. |
| `supportEmail` | string, optional | A host setting. |
| `accounts` | array | The accounts the caller can choose between, at most twenty: the caller's personal account, and every organisation account that has a DataTug plan record and of which the caller is a proven member. Each is `{accountId, kind, title, plan, role, pays}`, `kind` being `personal` or `organisation`; `plan` is the plan in force of that account (its `effectivePlan`, not the plan its record states); `pays` is `true` for every account that rule 4 of [REQ:payer-rules](#req-payer-rules) can charge when no usable project hint is given: each candidate, and the personal account when it is not a candidate and the number of candidates is not exactly one (it then pays, on Free, unless the client names a candidate); a client can ask the person which one. A space of another kind never appears. |

In the initial personal-only implementation, `accounts` has exactly one entry: the caller's proved personal account, with `kind: personal`, `role: owner`, and `pays: true`. The broader enumeration and chooser rule above is reserved for future implementation; the current server does not produce an incomplete organisation list as if it were authoritative.

`ai`:

| Field | Type | Meaning |
|---|---|---|
| `unit` | string | `questions`. |
| `enforced` | boolean | `false` while the server only observes: the numbers are then informative and nothing is refused by them. |
| `periodId` | string | The UTC month the numbers are for, `YYYY-MM`. |
| `used`, `limit`, `left` | number | `used` is the weighted use of the month ([REQ:usage-record](#req-usage-record)). `limit` is the effective `limits.aiQuestions` plus `aiExtraQuestions`. `left` is `max(0, limit - used)`, or 0 when the account is capped. |
| `resetsAt` | timestamp | The first instant of the next UTC month. |
| `today` | object | `{used, limit}`: the caller's own questions today (UTC) against the per-person daily ceiling, whichever account pays. The ceiling is set by configuration. `today.used` counts the questions admitted today, each once whatever the weight of its model; a question that was given back still counts toward the day. |
| `blocked` | string or null | The reason the next question would be refused by something other than the count, or `null`. The reasons are `daily`, `free_budget`, `unverified`, and `monthly` when the account is capped. `blocked` is `null` when nothing but the count could stop the next question, and so also when the month's count is simply used up (`left` is 0 and the account is not capped): `left` shows that. A client treats a value it does not know as "the next question will be refused". |
| `models` | array | The models a client may request for this payer: `{id, class, weight, default}`. Exactly one has `default: true`; a client that names no model gets it. See [REQ:models](#req-models). |

While `ai.enforced` is `true`, a person can start a question with a model of weight `w` when `ai.blocked` is `null` and `ai.left` is at least `w`. For an existing question, only a positive difference above its heaviest previously admitted weight needs room in `ai.left`; permission and the other guards still apply on every call. A client shows the plan, the account that pays, and `ai.left` of `ai.limit` with the reset date, and, while `ai.blocked` is not null, the reason. It does not compute any of those.

Fixtures: `plan-response-free.json`, `plan-response-free-protected.json`, `plan-response-pro.json`, `plan-response-pro-project-contributors.json`, `plan-response-pro-protected.json`, `plan-response-pro-one-left.json`, `plan-response-team-member.json`, `plan-response-several-accounts.json`, `plan-response-capped.json`, `plan-response-used-up.json`, `plan-response-unverified.json`, `plan-response-ended.json`, `plan-response-stale.json`, `plan-response-observing.json`.

#### REQ: models

The models a payer may use are a list, `ai.models`, set by configuration and different for different payers. It may hold several models. Each has a `class` and a `weight` (a positive integer), and `ai.models` holds only models whose class is in `limits.aiModelClasses`. The rules:

- **A client chooses from the list.** It offers the models of `ai.models`, preselects the one with `default: true`, and may show each weight (a model of weight 3 uses three questions of the allowance). It never offers a model that is not listed, and never computes cost or `left` from weights: it shows `left` from the server.
- **A request names its model in the field `model`** of the chat request ([REQ:ai-calls](#req-ai-calls)): an `id` of the list. A request that names none, or names `auto`, runs on the default. An `id` is an opaque string a client never interprets; it is also the name a client shows for the model.
- **A question counts its heaviest admitted weight** against the allowance, in `used`; `questions` counts it once, in the UTC month of its first admission ([REQ:usage-record](#req-usage-record)). The first call counts its full weight. A decision or score call stands for the default model, which has the lowest weight in `ai.models`. Each later call counts only a positive difference above the question's previous heaviest weight; a lighter or equal call adds no weight. That difference belongs to the UTC month in which the later call is admitted, even when the question began in an earlier month. A client names the same model on every chat call of one question; the server applies the heaviest-weight rule even if it does not. Every call, including one with no added weight, still passes its own admission and money guard.
- **A model that is not in the list is refused** with reason `model_class` (403), whether its class is not included in the plan or the server does not know it. Nothing is counted.
- **A call that would count more than `ai.left` is refused** with reason `monthly` (429) and nothing more is counted: compare the first call's full weight, or a later call's positive difference, with the allowance of that call's UTC admission month. A zero-difference call still needs permission and money admission. The refusal carries that month's `left` and next `resetsAt`, so a client can offer a lighter model or the next reset; weight already admitted remains counted.
- **Own key or own endpoint.** A person's own key or endpoint is no model of this list. The client calls it itself, from the person's machine or browser; it never sends the key or the address to this server, and a question answered this way is never counted or limited.

Fixtures: `plan-response-free.json` (one model), `plan-response-pro.json` (three models in two classes, two weights, one default), `plan-response-pro-one-left.json` (`left` below the weight of one model), `refusal-model-class.json`, `refusal-quota-monthly-weight.json`, `question-admissions.json` (later weight difference and month boundary).

### The AI calls

#### REQ: ai-calls

The AI calls of a client are the public protocol of the package `ai/cloudproto` of `github.com/strongo/aichat`, on the API base the client is configured with (its origin, and the `/v0/` prefix). The base is given to a client outside this page, as a setting of the client, and no response of this contract carries it:

- `POST /v0/ai/chat` (a stream of events), `POST /v0/ai/decision`, `POST /v0/ai/score`, `POST /v0/ai/interactions`, `GET /v0/ai/usage`. The interactions route records an interaction; it makes no model call and is never counted as a question or weight.
- A client sends `X-AI-Product: datatug` on every `/v0/ai/*` call.
- The model is the field `model` of the chat request body; `interactionId` is the field of the chat, decision and score request bodies that carries the question key ([REQ:question](#req-question)).
- The allowance after an answer is in `usage.allowance` of the last event of a chat stream (`response.completed`) and in `allowance` of `GET /v0/ai/usage` ([REQ:allowance-on-the-wire](#req-allowance-on-the-wire)).
- An error is an HTTP error with the body `{"error": {"code", "message"}}`, plus `limit` at a refusal ([REQ:refusal-body](#req-refusal-body)).

### Which account pays

#### REQ: ai-headers

A client may send two hints on every `/v0/ai/*` call:

- `X-AI-Project: <cloud project ID>`: the project the person is working in.
- `X-AI-Account: <accountId>`: the account the person has chosen, or has in view.

On `GET /v0/datatug/plan` the same two are query parameters, `project` and `account`, with one difference stated in [REQ:plan-endpoint-request](#req-plan-endpoint-request): there an `account` the caller is not a member of answers 403.

A hint only selects among accounts the server has itself verified. It never gives an account a plan, a role or a limit. On `/v0/ai/*` a hint the caller has no right to is ignored, not answered with an error that reveals whether the account or project exists. The product header `X-AI-Product: datatug` is required ([REQ:ai-calls](#req-ai-calls)).

#### REQ: payer-rules

For the initial personal Free/Pro implementation, the shared resolver used by this endpoint and the later AI meter returns only the caller's proved personal account. A project or account hint cannot shift its charge to another account. The wider organisation-capable implementation uses the following rules:

1. **A project hint is present.** The server reads the project's account from its own records and checks the caller is in the project. If either fails, the hint is ignored (rule 4).
2. **That account is an organisation with a paying plan, and the caller is a contributor of it:** the organisation's pool pays.
3. **Anything else about that project** (it belongs to a personal account, the caller's or another person's; or the caller is only a guest or viewer of the organisation): the caller's own personal account pays. A person invited into another person's project is counted against their own allowance, never the owner's.
4. **No usable project hint.** The candidates are the caller's personal account if it is on a paying plan, and every organisation with a paying plan of which the caller is a proven contributor. One candidate: it pays. None: the personal account pays, on Free. Several: the one named by `X-AI-Account` if it is a candidate; otherwise the personal account.

Roles that draw on an organisation's pool: `owner`, `admin`, `creator`, `contributor`, `member`. A viewer-like role, and anyone outside the space's `userIDs`, do not.

Security properties a client may rely on: a plan, a limit or a role is never read from a request; an account ID or a project ID from a request is used only after a membership check made from the space's own records; a person can never make another person's personal account pay; a member of an organisation can make only that organisation's pool pay, and their use is recorded under their ID in `byMember`; the person's own daily ceiling applies whichever account pays.

#### REQ: account-header-needed

A project may name the account it belongs to; where it names none, rule 4 applies, and a person with more than one candidate (their own paying plan and an organisation, or two organisations) draws on an organisation's pool only if the client names it. So a client sends `X-AI-Account: <the account in view>` on every `/v0/ai/*` call, when the account in view is one of `accounts` (a project of an account the person is not a member of has no header: rule 4 decides the payer, which the plan endpoint called without `account` names), and a command-line client sends the account the person chose. `GET /v0/datatug/plan` lists the candidates in `accounts`, with `pays`, so that a client with no account in view can ask the person once and remember the answer.

### What a question is

#### REQ: question

One question is one request of a person: all the model calls that serve one message they sent, a decision call included. A score call (`POST /v0/ai/score`) is a decision call: it carries the `interactionId` of its question, and counts, or is refused, as a decision call does ([REQ:models](#req-models)).

- The **question key** is the interaction ID of the request (the `interactionId` field, [REQ:ai-calls](#req-ai-calls)) when the client sends a valid one (a UUID). A client sends the same ID on the decision call, on every chat call, and on a retry of the same message. Without a valid ID the server derives the key from a digest of the user ID, the product and the question text (the last user message of a chat request, the text of a decision request); only the digest is kept, never the text.
- The question is counted once, when its first model call is admitted. One key covers a bounded number of calls, within a bounded time of the first (both set by configuration); the next call under the same key starts, and counts, a new **generation** with a fresh payer and product binding. A reused UUID after that boundary therefore starts a fully counted question rather than an expiry error. Each generation has an immutable identity separate from its reusable key.
- At first admission the server resolves and binds the payer account ID and product to that generation. On every later call of the live generation it re-resolves the payer and product and checks current permission. If either changes under the same live key, it refuses with 409 `question_context_changed`, without a `limit`, model call, count or money reservation; it never silently starts another generation under that key. A changed product can reuse the same key only when the client supplied an ID: the legacy digest includes product, so another product derives a different key and starts its own counted question. A payer change within the same product can keep a legacy digest and receives the 409. The message directs a UUID-capable client to start a new question with a fresh UUID for the newly selected payer, and says own-key use still works. A legacy digest client can send a genuinely new message/key or wait until the digest's bounded generation ends. An unverified permission or membership check fails closed with 503 `upstream`; a revoked member cannot continue drawing on the old account.
- Every admitted model call has a stable call ID and stores the immutable generation ID, its UTC admission month and day, and exact references to the count, day and money counters charged or reserved. Settlement or a proven release uses those admission references, even if it completes in another day or month. A cancellation, crash or unknown usage does not release already spent liability. Repeating settlement for a call ID changes nothing after the first application.
- **Not counted:** a request refused before any model call; a question whose only admitted call fails on our side or the provider's before any output (it is given back); anything answered with the person's own key.
- **Counted:** a question the person aborts, cancels or disconnects from, at any moment; a question that fails mid-answer.

**Two accepted cases for a client that sends no ID**, which are counted as written and not as errors: (1) when a first pass is empty and the client retries with a different user message, the retry is a second question; (2) the same text sent twice within the time above ("yes", "continue") is one key, so it is counted once until the call limit of the key is reached. A client that sends an ID with every question, and the same one on every call of it, has neither. A fresh generation under an old key never changes the identity or admission references of earlier calls.

Fixtures: `question-admissions.json` (weight and period accounting, generation reuse and late settlement), `question-context.json` (payer and product binding, changed context and revoked membership), `refusal-question-context-changed.json`.

#### REQ: allowance-on-the-wire

The last event of a chat stream (in `usage.allowance`) and `GET /v0/ai/usage` (in `allowance`) carry the allowance as `{unit, used, limit, resetsAt}`. When `unit` is `questions`, a client shows `max(0, limit - used)` as what is left after each answer. The allowance on the wire shows neither `capped` nor `blocked`: after a refusal with `limit`, a client calls `GET /v0/datatug/plan` again; after an answer it may do so, but need not. While `ai.enforced` is `false` the unit may be another one; a client shows the unit it is given, and never compares a `used` with a `limit` of another unit.

### What a person is told when a question is refused

#### REQ: refusal-body

A refusal is an HTTP error with a JSON body:

```json
{
  "error": {"code": "quota", "message": "A full sentence for a person."},
  "limit": {"v": 1, "reason": "monthly", "...": "..."}
}
```

`error.code` and `error.message` are the same as a client already handles; `error.message` is always a complete sentence that says what happened, what the person can do, and that the person's own key works; where a reset or a plan would help, it says when and where. A client that knows nothing of `limit` shows `error.message`. A client that meets a `limit.v` other than 1 shows `error.message` only. A client that knows `limit` may build its own sentence from the fields, and then still names the own-key option. A client must never parse `error.message`. A 403 that carries `limit` is a refusal, not a sign-in problem: on the decision routes too, a client reads `limit.reason` before it treats a 403 as an authentication failure.

`limit`, present for the named limit reasons of the table and absent for `question_context_changed`, `rate_limited` and `upstream`:

| Field | Type | Meaning |
|---|---|---|
| `v` | number | `1`. |
| `reason` | string | One of the reasons below. |
| `capped` | boolean | The money guard has stopped this account's included AI for the month. |
| `unit` | string | `questions`. |
| `payer` | string | `personal` or `organisation`. |
| `accountId`, `accountTitle` | string | The account that was to pay. |
| `plan` | string | Its plan in force. |
| `used`, `limit`, `left` | number | The monthly allowance of that account, whatever the reason. |
| `resetsAt` | timestamp, optional | When the refusal stops applying: the next UTC day for `daily`, the next UTC month for `monthly` and `free_budget`. Absent for `unverified`, `model_class` and `too_large`, which a reset does not end. |
| `ownKeyWorks` | boolean | `true`. |
| `canUpgrade` | boolean | As in [REQ:plan-endpoint-response](#req-plan-endpoint-response): `false` for a member of an organisation who is not its owner or admin. |
| `upgradeUrl` | string | As there. |

| `limit.reason` | HTTP status | `error.code` | Meaning |
|---|---|---|---|
| `monthly` | 429 | `quota` | The count is used up, or `capped` is true, or `left` is below the weight of the model asked for ([REQ:models](#req-models)). |
| `daily` | 429 | `quota` | The person's daily ceiling. |
| `free_budget` | 429 | `quota` | All free AI is used up for the month, for everyone. |
| `unverified` | 403 | `invalid` | A Free allowance needs a trusted sign-in: a federated sign-in, or a verified email. Nothing was counted. |
| `model_class` | 403 | `invalid` | The model that was asked for is not in the payer's `ai.models`: its class is not included in the plan, or it is not known. |
| `too_large` | 413 | `invalid` | The question sends more than included AI accepts for one call: narrow the tables, or use the own key. |
| none: `question_context_changed` | 409 | `question_context_changed` | The payer account or product differs from the live question's first admitted call. Start a new question with a fresh UUID for the newly chosen payer, or use an own key. A legacy digest client can send a genuinely new message or wait for the current digest generation to end. Nothing was sent to a model or reserved for this call. |
| none: `rate_limited` | 429 | `rate_limited` | A race for the counter was lost, or requests came too fast. A `Retry-After` header gives the seconds to wait. Nothing was counted. |
| none: `upstream` | 503 | `upstream` | The count or money counter cannot be read or written, the caller's personal account cannot be found, or current membership cannot be verified. Nothing was sent to a model, nothing was counted. (A plan record that cannot be read is no refusal: the person gets Free, [REQ:fail-towards-free](#req-fail-towards-free).) |

At every refusal nothing was sent to a model and nothing was counted, except where a question was already running. Everything that is not AI continues to work.

Fixtures: `refusal-quota-monthly-free.json`, `refusal-quota-monthly-member.json`, `refusal-quota-monthly-weight.json`, `refusal-quota-capped.json`, `refusal-quota-daily.json`, `refusal-quota-free-budget.json`, `refusal-unverified.json`, `refusal-model-class.json`, `refusal-too-large.json`, `refusal-question-context-changed.json`, `refusal-rate-limited.json`, `refusal-upstream.json`. The `message` in each is a placeholder: the wording is the server's and is not part of the contract.

### The public count of Founding places

#### REQ: offer-endpoint

`GET /v0/checkout/offer?site=datatug&offer=datatug-founding&mode=live`, on the same configured API base as [REQ:plan-endpoint-request](#req-plan-endpoint-request), answers 200 with:

```json
{"offer": "datatug-founding", "percentOff": 15, "places": 6, "left": 4, "open": true}
```

- `percentOff`, `places` and `left` are numbers set by the offer; the ones above are made up.
- `left = max(0, places - activeBuyers)`, where `activeBuyers` is the number of distinct buyers with at least one qualifying live paid DataTug subscription, whether or not that subscription has this offer. A person with two qualifying subscriptions counts once; an invited buyer counts once. A proved full refund ends that subscription's Pro service immediately for this count, even if the provider still reports it active; a partial or unproved refund does not. Another qualifying paid subscription keeps the buyer counted. When the count falls, new buyers may claim a newly available place while the offer is running. Existing subscription grants and already quoted payment forms keep their terms.
- The public `left` is a snapshot of active buyers, not the number of unreserved payment forms. A checkout reservation protects an issued quote even while payment is pending; at the last available capacity a new request can receive `offer_busy` while public `left` is positive. A reservation is released only after its predecessor form is confirmed terminal and unpaid. The checkout answer, not this cached snapshot, decides whether a particular buyer gets the offer.
- `open` is `false` when no place is left or the offer is not running. A previously issued full-price form does not gain a discount merely because the count later falls: its quoted amount remains authoritative. The buyer may keep that form or close and reconcile it as terminal and unpaid before starting a newly eligible checkout.
- It needs no sign-in and reveals nothing about any customer. A browser may call it from the storefront's own origins. It answers with `Cache-Control: public` and a maximum age of one minute: the page shows a number, and the checkout decides. A person who presses Subscribe when the last place has just gone is told so before the payment form ([REQ:session-answer](#req-session-answer)).
- A page sends `mode=live`. Test and live each have their own count.

Fixtures: `offer.json`, `offer-none-left.json`.

### Starting a purchase

A plan is bought after signing in, so a payment always lands on an account, and the plan appears there within seconds, with nobody doing anything else.

#### REQ: session-request

`POST /v0/checkout/session`, on the same configured API base as [REQ:plan-endpoint-request](#req-plan-endpoint-request), `Content-Type: application/json`, `Authorization: Bearer <Firebase ID token>`, body:

| Field | Type | Meaning |
|---|---|---|
| `site` | string | `datatug`. |
| `plan` | string | The plan ID: `datatug-<tier>-monthly` or `datatug-<tier>-annual`, `<tier>` being `pro`, `team`, `business` or `company`. |
| `mode` | string | `live` or `test`. A page sends `live`. |
| `spaceId` | string, optional | An existing organisation account to buy the plan for. |
| `accountTitle` | string, optional | The title of the organisation to create, when `spaceId` is absent. Default: the buyer's display name followed by "'s team". |

The server, not the client, chooses the account:

- `pro`: the buyer's personal account.
- `team`, `business`, `company` with a `spaceId`: that space, if the buyer is its owner or admin and it is an organisation account.
- `team`, `business`, `company` with no `spaceId`: no account is created by this request. The organisation is created, once, when the payment completes, with the buyer as owner and `accountTitle` as title.

An organisation plan for a person who already has Pro is a new purchase for a second account, never a change of the Pro subscription.

Fixtures: `checkout-session-request-personal.json`, `checkout-session-request-organisation-new.json`, `checkout-session-request-organisation-existing.json`.

#### REQ: session-answer

The answer is 200 with `clientSecret`, `sessionId` and `mode` (the mode the session was made in), and these:

| Field | Type | Meaning |
|---|---|---|
| `accountId` | string, optional | The account the plan will land on. Absent for an organisation that is created when the payment completes. |
| `accountKind` | string | `personal` or `organisation`. |
| `offer` | object, optional | `{id, applied, percentOff, left}`, with additive `reserved` and `duration` on newer answers. Absent when this launch offer does not apply to the plan. `applied: true` means its discount is currently payable; `reserved: true` means a contingent launch place is held for this payment form, not an earned grant. Thus an invitation can be the payable discount while the launch place is reserved (`applied: false`, `reserved: true`). `duration` is `forever` for the launch terms. Original answers without the additive fields remain valid. |
| `appliedDiscount` | object, optional | The discount actually frozen into this payable quote: `{kind, percentOff, duration?, durationMonths?}`. `kind` is `none`, `launch` or `invitation`; `percentOff` is an integer. `duration` is `forever`, `repeating` or `once` when there is a discount; `durationMonths` is a positive integer only for `repeating`. A replay returns the same frozen quote. This field does not promise that a contingent launch reservation has become an entitlement. Original answers without it remain valid. |
| `amount` | object | `{currency, list, due, taxIncluded}`: `currency` is an ISO 4217 code in lower case; `list` and `due` are integers in the currency's minor unit, `due` is what the form will charge for the first period, and `taxIncluded` says whether the amounts include tax. |

A client shows `amount`, `offer` and `appliedDiscount` from the answer, not from its own tables, and never infers `amount.due` from either discount object. `amount.due` is always the amount this form charges. If `offer.reserved` is true while `appliedDiscount.kind` is `invitation`, the page can explain the reserved launch place separately from the invitation discount that is currently payable; it never calls that reservation an earned lifetime grant before confirmed payment.

Fixtures: `checkout-session-answer-personal.json`, `checkout-session-answer-invitation-reserved.json`, `checkout-session-answer-organisation-new.json`, `checkout-session-answer-list-price.json`, `checkout-session-answer-no-offer.json`.

#### REQ: session-errors

A checkout error is a JSON object with `code` and optionally `message`, with known examples below. The table is not closed. A client shows `message` when present; otherwise it shows a general sentence. For an unknown code it offers neither a retry nor sign-in based on a guessed meaning.

| Status | `code` | When |
|---|---|---|
| 401 | `sign_in_required` | No credential. Nothing was created. The page keeps the person's choice, asks them to sign in, and asks again. |
| 503 | `not_available` | The server cannot establish the buyer or account, or cannot complete a required availability check. This request has not issued a new payable form; provider price or coupon reads, or confirmed Customer creation, may already have occurred, and an earlier open form may still exist. |
| 403 | `not_account_admin` | The buyer may not buy for that space. The answer is identical for a space that does not exist. |
| 400 | `plan_not_for_account` | The tier does not fit the kind of account (a tier for organisations for a personal account, or the reverse). |
| 409 | `already_subscribed` | The account already has a live subscription. When the buyer's earlier payment form turns out to have been paid, the body also carries that form's `sessionId`, so the page can show the thank-you. |
| 409 | `offer_busy` | The last Founding places are held by open payment forms. No form is made and nothing is charged; the person is told to try again in a few minutes. A `Retry-After` header gives the seconds. |
| 409 | `checkout_resolving` | The buyer's frozen checkout operation has an ambiguous provider Customer or session result, or its confirmed result is not yet durably committed. No replacement payable form is issued. Repeat the same signed-in selection so the server can recover that operation; do not infer that no payment happened or start another operation. |

A buyer has at most one open payment form. A replacement is issued only after the earlier form is confirmed terminal and unpaid; otherwise the server reuses the earlier form or keeps the request resolving. A merely elapsed local clock is not proof that the earlier form cannot be paid.

Fixtures: `checkout-error-sign-in-required.json`, `checkout-error-not-available.json`, `checkout-error-not-account-admin.json`, `checkout-error-plan-not-for-account.json`, `checkout-error-already-subscribed.json`, `checkout-error-already-subscribed-no-session.json`, `checkout-error-offer-busy.json`, `checkout-error-resolving.json`.

#### REQ: after-payment

The payment form is drawn from `clientSecret`. The checkout page draws the form and thank-you. For the current personal Pro purchase, the return page polls the authenticated status of that **same session** for a bounded time and treats only its literal `ready: true` as delivery. Readiness requires the accepted subscription still to own the personal account and its purchase's Pro plan write to be applied and effective. An old Pro record from a different purchase does not make the new purchase ready. If readiness remains false, the page says the plan is on its way. `GET /v0/datatug/plan` still reports the general account plan but is not this purchase's delivery signal. A test-mode purchase never changes the live plan endpoint ([REQ:test-record](#req-test-record)). The wider organisation purchase examples remain future contract shapes and are not implemented by this personal Pro return flow.

### The fixtures

#### REQ: fixtures

`testdata/contract/` holds one JSON fixture per shape of this page, each named in this page, and `CHECKSUMS`: one line per fixture, `<SHA-256 of the file as 64 lower-case hex digits>`, two spaces, the file name, sorted by name, ending with a line feed (`shasum -a 256 -c CHECKSUMS` reads it). The test of `contract4datatug/contract_test.go` fails when a fixture is not valid JSON, is not listed, is listed and missing, or does not match its digest. It reads nothing but the fixtures. A second test, `contract4datatug/page_test.go`, fails when a fixture is not named in this page; it checks this repository's own page and is not copied.

The original plan and checkout example fixtures remain version-1 compatibility examples. The `state-table.json` fixture changes with the full-refund policy; its digest changes accordingly. New personal Pro `projectContributors`, protected-project, `checkout_resolving` and frozen discount/reservation examples are additive.

A repository that uses the fixtures copies the whole directory and `contract_test.go`, byte for byte, and runs the same test against its copy. The layout a copy needs:

- `testdata/contract/` at the repository root, with `CHECKSUMS` inside it;
- `contract_test.go` alone in a directory one level below the root (any name; the file is an external test package, so no other file is needed);
- the line `testdata/contract/** -text` in the repository's `.gitattributes`, so that a checkout never changes a line ending and a digest holds on every machine.

A fixture is changed here first, with `CHECKSUMS`, and then copied.

| Group | Fixtures | What they show |
|---|---|---|
| Plan record | `plan-record-pro-active.json`, `plan-record-pro-project-contributors.json`, `plan-record-pro-protected.json`, `plan-record-team-cancel-scheduled.json`, `plan-record-pro-past-due.json`, `plan-record-ended-refunded.json` | The documents of [REQ:plan-record](#req-plan-record), including the paired protected-project allowance. |
| Count | `ai-usage-record.json`, `ai-usage-record-capped.json` | The documents of [REQ:usage-record](#req-usage-record); the first has `used` above `questions`. |
| State table | `state-table.json` | The cases of [REQ:state-table](#req-state-table). |
| Plan endpoint | `plan-response-free.json`, `plan-response-free-protected.json`, `plan-response-pro.json`, `plan-response-pro-project-contributors.json`, `plan-response-pro-protected.json`, `plan-response-pro-one-left.json`, `plan-response-team-member.json`, `plan-response-several-accounts.json`, `plan-response-capped.json`, `plan-response-used-up.json`, `plan-response-unverified.json`, `plan-response-ended.json`, `plan-response-stale.json`, `plan-response-observing.json`, `plan-error-not-a-member.json` | A Free person with one model and an explicit zero protected-project pair; a Pro owner with three models in two classes and an explicit protected-project pair; legacy project-contributor allowance; a Pro owner with one question left; a member of an organisation; a person with two accounts that could pay; an account stopped for the month; a Free month used up (`blocked` is `null`); a sign-in that is not trusted; an ended subscription, with an organisation whose plan ended among `accounts`; a record that no longer holds (`effectivePlan` differs); a server that only observes (`ai.enforced` false); the 403. |
| Refusals | `refusal-quota-monthly-free.json`, `refusal-quota-monthly-member.json`, `refusal-quota-monthly-weight.json`, `refusal-quota-capped.json`, `refusal-quota-daily.json`, `refusal-quota-free-budget.json`, `refusal-unverified.json`, `refusal-model-class.json`, `refusal-too-large.json`, `refusal-question-context-changed.json`, `refusal-rate-limited.json`, `refusal-upstream.json` | One body per row of [REQ:refusal-body](#req-refusal-body). The status of each is in that table. |
| Question admission | `question-admissions.json`, `question-context.json` | Heaviest weight, cross-month deltas and settlement, generation reuse, immutable payer and product, membership checks and refusal without a charge. |
| Offer | `offer.json`, `offer-none-left.json` | [REQ:offer-endpoint](#req-offer-endpoint). |
| Purchase | `checkout-session-request-personal.json`, `checkout-session-request-organisation-new.json`, `checkout-session-request-organisation-existing.json`, `checkout-session-answer-personal.json`, `checkout-session-answer-invitation-reserved.json`, `checkout-session-answer-organisation-new.json`, `checkout-session-answer-list-price.json`, `checkout-session-answer-no-offer.json`, `checkout-error-sign-in-required.json`, `checkout-error-not-available.json`, `checkout-error-not-account-admin.json`, `checkout-error-plan-not-for-account.json`, `checkout-error-already-subscribed.json`, `checkout-error-already-subscribed-no-session.json`, `checkout-error-offer-busy.json`, `checkout-error-resolving.json` | [REQ:session-request](#req-session-request), [REQ:session-answer](#req-session-answer), [REQ:session-errors](#req-session-errors). The status of each error is in that table. |

#### REQ: numbers-are-configuration

No price, allowance, weight of a model, count of places, ceiling or length of a grace is part of this contract. Each is set by configuration on the server, and a client takes it from a response. A number in a fixture is made up and says nothing about any plan, and a model `id` in a fixture is made up and names no real model; a client must not use either as a default. The `message` of a fixture is a placeholder.

## Acceptance Criteria

### AC: show-plan-and-left

Given the answer in `plan-response-pro.json`
When a client shows the plan and the allowance
Then it shows the plan `pro`, `ai.left` of `ai.limit` questions, the reset date from `ai.resetsAt`, and a link to `manageUrl`, and it computes none of them.

### AC: free-without-record

Given a person with no plan record, and the answer in `plan-response-free.json`
When a client shows the plan
Then it shows Free with the numbers of the response, and no link to manage a subscription.

### AC: model-choice

Given the answers in `plan-response-free.json` and `plan-response-pro.json`
When a client shows the choice of model
Then for Free it offers the one model listed, and for Pro the three listed, preselects the one with `default: true`, shows the weight of each, and never offers a model that is not in `ai.models`; the request it sends names the chosen `id` in `model`, or no model (the default).

### AC: model-weight-and-left

Given the answer in `plan-response-pro-one-left.json` (`ai.left` is 1, one model has weight 3) and the body of `refusal-quota-monthly-weight.json`
When a client shows what the person can ask
Then it does not offer the model of weight 3 as available now, still offers the models of weight 1, and on the refusal of a model whose weight is above `limit.left` it says so and offers a lighter model; it computes none of the numbers.

### AC: cross-month-question

Given `question-admissions.json`
When a later call of one live question names a heavier model after a UTC month boundary
Then the first month keeps the one unweighted question and its first weight, the later month gets only the positive weight difference, and a refusal uses the later month's next reset. Settlement on the following day uses the call's stored admission references and leaves the new month's money counter unchanged. A later admitted call with no positive weight difference still passes its own money guard and creates its own reservation. Reusing the key after the bounded lifetime begins a new counted generation without changing old call references.

### AC: question-context

Given `question-context.json` and `refusal-question-context-changed.json`
When a live question's resolved payer or product changes
Then the call is refused with 409 and a complete next action, without a `limit`, model call, count or money reservation. This includes a same-product legacy digest whose payer changes; a product change derives another legacy digest and does not reuse the old key. A revoked or unverifiable membership never permits another call against the old payer; the client can use a new UUID for the newly selected payer. Every accepted call is checked again.

### AC: model-not-included

Given the answer in `plan-response-free.json` and the body of `refusal-model-class.json` received with its 403
When a client has asked for a model that `ai.models` does not list
Then it tells the person that the plan does not include that model, offers the models of `ai.models` and the own key or endpoint, and counts nothing.

### AC: organisation-member

Given the answer in `plan-response-team-member.json`
When a client shows it to a member of the organisation
Then it shows that the organisation's pool pays, shows `ai.left` of the pool, does not offer an upgrade (`canUpgrade` is `false`) and says to ask an admin of `accountTitle`, and sends `X-AI-Account` with that `accountId` on its AI calls.

### AC: several-accounts

Given a client with no account in view and the answer in `plan-response-several-accounts.json`, where two entries of `accounts` have `pays: true`
When the client is about to send its first AI call
Then it asks the person once which account should pay, remembers the answer, and sends it as `X-AI-Account` on every `/v0/ai/*` call; it passes `account` to the plan endpoint only with an `accountId` taken from `accounts`.

### AC: bad-account

Given the body of `plan-error-not-a-member.json` received with its 403
When a client has called `GET /v0/datatug/plan` with an `account`
Then it drops that account, asks again without it, and shows the account named by the answer; it does not say whether the account exists.

### AC: blocked-with-questions-left

Given the answers in `plan-response-capped.json` and `plan-response-unverified.json`
When a client shows what is left
Then in both it shows that the next question will be refused, with the reason from `ai.blocked`, and in the second one `ai.left` is not 0 although the question will be refused.

### AC: used-up

Given the answer in `plan-response-used-up.json`, whose `ai.left` is 0 and whose `ai.blocked` is `null`
When a client shows what is left
Then it shows that the included questions are used up until `ai.resetsAt`, offers the own key and, where `canUpgrade` is `true`, a plan, and it does not read `blocked: null` as "a question can be asked": a person can ask a model of weight `w` only when `blocked` is `null` and `left` is at least `w`.

### AC: observing

Given the answer in `plan-response-observing.json`, whose `ai.enforced` is `false`
When a client shows the allowance
Then it shows the numbers as information, does not stop the person from asking because of them, and says nothing about a limit.

### AC: ended-and-past-due

Given the answers in `plan-response-ended.json` and `plan-response-stale.json`
When a client shows the plan
Then for the first it shows Free and that the plan ended, with a link to `upgradeUrl`; for the second it shows the plan in force (`effectivePlan`, Free) and that the last payment failed, with a link to `manageUrl`, as [REQ:status-meaning](#req-status-meaning) says.

### AC: stale-record

Given the answer in `plan-response-stale.json`, whose `plan` is `pro` and whose `effectivePlan` is `free`
When a client shows the plan
Then it shows the effective plan and the effective limits, not the plan of the record.

### AC: refusal-sentence

Given each body of `refusal-quota-monthly-free.json`, `refusal-quota-monthly-member.json`, `refusal-quota-capped.json`, `refusal-quota-daily.json`, `refusal-quota-free-budget.json`, `refusal-unverified.json`, `refusal-model-class.json` and `refusal-too-large.json`
When a client receives it with the status of its row of [REQ:refusal-body](#req-refusal-body)
Then it tells the person what happened, when it resets (where `resetsAt` is present), that their own key works, and where to get a plan (only while `canUpgrade` is `true`; where it is `false`, as in `refusal-quota-monthly-member.json`, it says to ask an admin of `accountTitle`); a client that does not know `limit` shows `error.message`.

### AC: refusal-without-limit

Given the bodies of `refusal-rate-limited.json` and `refusal-upstream.json`
When a client receives them
Then it shows `error.message`, treats nothing as counted, and offers the own key.

### AC: record-rows

Given each case of `state-table.json`
When the facts of the case are given to the function of [REQ:state-table](#req-state-table)
Then the outcome is the case's `outcome`, and for `write` the record equals the case's `record` apart from `updatedAt` and `aiExtraQuestions`.

### AC: record-shapes

Given each fixture whose name begins `plan-record-` or `ai-usage-record`
When it is read as the document of [REQ:plan-record](#req-plan-record) or [REQ:usage-record](#req-usage-record)
Then every field of the fixture is a field of that requirement and every required field is present.

### AC: founding-count

Given `offer.json` and `offer-none-left.json`
When a pricing page shows the number of places
Then it shows `left` of `places` for the first, and that none is left for the second, and it never counts open payment forms.

### AC: purchase-flow

Given a person who is not signed in and presses Subscribe on a plan
When the page posts the request of `checkout-session-request-personal.json` without a credential
Then it receives the 401 of `checkout-error-sign-in-required.json`, keeps the chosen plan, signs the person in, and posts the request again with the credential; the answer is the one of `checkout-session-answer-personal.json`, whose `amount` and `offer` the page shows before it draws the payment form.

### AC: no-place-left

Given the answer in `checkout-session-answer-list-price.json`
When the page is about to draw the payment form
Then it says before the form that the offer is taken and shows the quoted `amount.due`, without inferring it from `offer` or `amount.list`.

### AC: invitation-with-reserved-launch-place

Given `checkout-session-answer-invitation-reserved.json`
When the page is about to draw the payment form
Then it shows `amount.due` as quoted, names `appliedDiscount` as the payable invitation discount, and describes `offer.reserved` as a contingent launch place without calling it an earned grant or adding its percentage to the invitation.

### AC: purchase-refusals

Given the bodies of the `checkout-error-` fixtures
When a page receives each with its status from [REQ:session-errors](#req-session-errors)
Then it shows the person a sentence for it, offers a later retry for `offer_busy`, offers a same-selection recovery retry for `checkout_resolving`, offers sign-in only for `sign_in_required`, and shows the thank-you for `already_subscribed` only when the body carries a `sessionId` (`checkout-error-already-subscribed.json` does, `checkout-error-already-subscribed-no-session.json` does not). A recovery retry never starts a second payable operation.

### AC: new-organisation-purchase

Given the answer in `checkout-session-answer-organisation-new.json`, which has no `accountId`
When the payment form completes
Then the page does not name an account yet, polls `GET /v0/datatug/plan` until an organisation entry of `accounts` that was not there before carries the bought plan, and takes the `accountId` of that entry.

### AC: one-question-id

Given a person who sends one message that needs a decision call and several chat calls
When a client makes those calls
Then it sends the same `interactionId` on every one of them, and on a retry of the same message.

### AC: fixtures-intact

Given a copy of `testdata/contract/` and of `contract_test.go` in a client's repository, in the layout of [REQ:fixtures](#req-fixtures)
When its tests run
Then they pass when every fixture is byte for byte the one here, and fail when a fixture is edited, added, removed or not listed in `CHECKSUMS`.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
