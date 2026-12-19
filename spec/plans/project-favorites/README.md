---
format: https://specscore.org/plan-specification
status: Draft
---

# Plan: Private project favorites across item types

**Status:** Draft
**Source:** none
**Date:** 2026-10-27
**Owner:** alex
**Supersedes:** —

## Summary

Board page → star → stay on the board with a confirmed favorite state → Boards list shows the same favorite → refresh or another device reads the account state. A failure keeps the current state and offers retry. The same storage contract supports query, card, meaning and database references.

## Approach

Favorites are personal preferences about projects, not shared project assets. Store them in the single owner-only collection `users/{uid}/ext/datatug/favorites`, with one document per exact project authority and branch and items containing `type`, `id` and server-assigned `createdAt`. This explicitly user-owned placement reuses the DataTug user extension while keeping the shared user index untouched. Each project document is limited to 500 short references, well below Firestore's document limit; a visible capacity error requires removing an item before adding another. Firebase authentication supplies the UID; the body cannot select another owner. HTTPS list/set endpoints use atomic read/write transactions and never fetch bookmarked content or confer project access. Firestore rules permit only the owner to read this subtree and deny client writes. Anonymous visitors keep browser-only favorites. Signed-in users use the server and receive an error on failure; they never silently fall back to device state. Existing browser choices are not silently uploaded. Local-agent favorites stay unavailable until an agent principal can be attested.

The frontend keys state by actor and the entire project reference, clears it and cancels subscriptions synchronously on authentication changes, fences stale completions and serializes each project's writes. Every request carries the invocation's expected actor; the backend compares it to the verified UID before accessing storage, so a token-refresh retry cannot move a previous account's intent to a new account. Loading disables the star; failed reads and writes provide retry. Favorites do not bypass ordinary board/query authorization. Missing or renamed targets remain soft references and are not automatically opened or deleted. Chart view preferences remain browser choices, separate from favorites.

Release requires the backend dependency to be consumed by its hosts and the owner-only rules to deploy before account favorites are enabled. The user authorized publication and merging on 2026-10-27 after verification. The privacy rules and shared core are merged; backend and application verification precede their integration, followed by the cloud host dependency update. Production availability requires the host deployment receipt.

## Tasks

### Task 1: Persist private typed project favorites

**Verifies:** none
**Status:** planning

Implement bounded reference validation, actor-derived storage paths, idempotent set/remove and atomic preservation of unrelated items. Test independent users, projects, branches, item types, duplicate saves, removal and failure behavior.

### Task 2: Connect the board journey

**Verifies:** none
**Status:** planning

Use the generic favorite contract for the board title star and favorite-board list. Cover account changes, navigation, delayed responses, read/write errors and guest behavior. Confirm reload persistence against the paired endpoint.

### Task 3: Verify read privacy and accumulated UI changes

**Verifies:** none
**Status:** planning

Test owner versus shared-Space peer, unrelated user and anonymous reads, missing paths, list operations and denied direct writes in the Firestore emulator. Run focused browser journeys, application build, lint, unit tests and independent review. Keep the local source and verification results available for the final integration batch.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/plan-specification*
