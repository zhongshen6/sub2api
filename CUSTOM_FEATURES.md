# Custom features

The custom implementation revision follows `MAJOR.MINOR.PATCH-custom.N`.
Local changes advance only N. Synchronizing an official stable upstream Release
advances only MAJOR.MINOR.PATCH and preserves N.

## Administrator user notes

Dashboard user-trend legends prefer the user's administrator note, falling back
to username, email and user ID. Usage Records offers a User Notes column in its
existing column settings. It starts hidden and preserves saved column choices.
Notes are returned only by administrator endpoints, not public usage responses.

## Intelligence checks

Open Intelligence Checks beside Accounts in the administrator sidebar. It embeds
the existing `0.4.4-ciallo.1` Candy application's four complete tests: candy,
Ciallo, fingerprint attribution and pelican drawing. Its tabs, controls, selection,
batch operations, previews, cancellation, retry/grading rules and history format
are retained. Native OpenAI OAuth and API accounts are read from Sub2API, including
their scheduling state. The original credential-type filters remain available.
The existing enable switch directly updates that account's native scheduling
state for both OAuth and API accounts, using the account management service and
its scheduler-cache invalidation. No separate credential-file edit is required.

Requests run through `OpenAIGatewayService.Forward` on the selected account.
Sub2API owns authentication, refresh, proxies, model mapping and protocol handling.
There is no extra downstream key, plugin executor or provider client. These are
administrator diagnostics and do not create a downstream-user billing record;
their actual provider usage still consumes that account's quota.

Each test retains its original latest 20 records per account under
`DATA_DIR/intelligence/state.json` (`./data` when DATA_DIR is unset). A public
static UI document contains no account data or authentication token; operations
require the signed-in full administrator's existing API session.

## Default account-test prompt

In the native account connection dialog, click the prompt label at the bottom
right, edit it and press Enter. Escape cancels an edit. The shared default is
stored in the database and used by ordinary text probes. Explicit media prompts
and the compaction probe retain their native payloads.

## Billing and token adjustments

Open Settings, then Gateway, then Billing and Token Adjustments. Changes are
saved independently of the general settings form and activate without a restart.
Rules are stored in the database and restored at startup. Existing request records
are not recalculated when a rule changes. Only the first matching rule applies.

The initial rule matches `gpt-*` and independently selects each request with a
5% probability. Selected requests move all cached input into ordinary input;
other requests keep their cache counts. Total input remains unchanged. The
request's rule snapshot and random draw are reused by every response frame,
retry and billing task, including each separate WebSocket turn.
Per-rule settings control requested-model/endpoint patterns, key/group selectors,
token deltas and whether billing, downstream responses, or both are affected.
Upstream requests and the provider's own usage and bill are unchanged.
