Transaction control: before money moves, ask whether the transaction may go on. Your rules
and limits answer `allow`, `deny` or `review`, and the limits stay reserved until you say
what happened.

## The path of a transaction
1. Create a policy with rules and limits (`createPolicy`) and publish it (`publishPolicy`).
2. Give it to a context, the name of a flow of yours, with a mode (`putContext`).
3. Before each transaction, call `createDecision` with an `Idempotency-Key` and obey `outcome`.
4. After an `allow`, call `confirmDecision` when the transaction happened, or `releaseDecision`
   when it did not. Without either, the reservation returns to the limits at `expires_at`.

A decision never moves money and never reads a balance.

## Outcome and verdict
`outcome` is the only field to obey. `verdict` is what the policy said. They differ in the
mode `advisory`, which lets everything go on so that you can watch a policy before you
enforce it.

A rule that reads a field the request does not have is `inconclusive` and gives `review`:
silence never becomes an `allow`.

## Reviews
A `review` reserves nothing and waits for a person until `expires_at`, by the
`review_expires_in` of the policy. `listReviews` is the queue. `approveReview` turns the
`outcome` into `allow` and reserves the limits; `refuseReview` and the deadline end it. Your
app learns by the events `mamori.review.approved.v1`, `mamori.review.refused.v1` and
`mamori.review.expired.v1`, or by `getDecisionOutcome`. Go on only when `outcome` is `allow`.

## Simulations
`createSimulation` tries the draft of a policy on what a context was already asked, so you see
what would change before you publish. It runs later and changes nothing: read `getSimulation`
until `status` is `done` or `failed`.

## Amounts and time
Amounts are strings with a positive 64-bit integer in the minor unit of the asset: `"15000"`
is R$ 150,00. The hours and the periods of a limit follow the clock of the server, in the
timezone of the limit. A window that crosses midnight, such as 20:00 to 06:00, counts whole
on the day it opened.

## Tenant
The tenant comes only from the `tid` claim of the access token. It never appears in a
path, body or header.

## Scopes
The access token is a JWT signed with `ES256`, validated against the issuer's JWKS. A token
that fails validation is `401` `KUMI-0002`. Each operation needs one scope, in its `security`
requirement; without it the answer is `403` `KUMI-0004`. The `x-kumi-scopes` block at the root
of this document declares every scope with who may call it (`callers`) and its marks:

- `money` (`mamori:decisions:write`): only an app, or Kura through the connection your people
  made, with a DPoP-bound token (RFC 9449).
- `fresh_mfa` (`mamori:policies:publish`): only a person who signed in with a second factor in
  the last 10 minutes.
- `step_up` (`mamori:policies:write`, `mamori:reviews:write`): a token issued to a person
  proves the second factor, unless the tenant made it optional. An app's token passes, and
  `mamori:reviews:write` takes no app.

## Errors
Errors are `application/problem+json` (RFC 9457) with a stable `code`. Each operation lists
its codes.
