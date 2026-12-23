# Domain rules of Mamori

What the service does and must keep doing. ADR 43 of `kumi-blocks/architecture` says why. Update this file in the
same commit that changes the behavior.

## Scope

- Mamori decides, reserves limits and records. It does not move money, read balances or call Kura, and works for a tenant that contracted nothing else.
- Contexts that start with `kura:` are refused until the ledger integration exists.

## Policies

- Every rule runs and the most severe effect wins: `deny`, `review`, `allow`. No match and no exceeded limit is `allow`.
- Any error while a rule runs is inconclusive and gives `review`. So does a limit per account or group without that field. A missing field never becomes `allow`.
- A rule that reads `amount` names its asset, and runs only for it.
- A published version never changes. The version in force is read in the transaction of each decision; only compiled versions are cached.
- Draft edits and publishes are guarded by the draft `revision`, reverts by the version in force, contexts by their own `revision`. Repeating a call that already happened answers what it did.
- A counter belongs to the code, measure, asset, period, timezone, window and `per` of its limit. A new ceiling or `on_exceed` keeps what was used; any other change starts from zero.

## Limits

- The clock is the server's. Periods are calendar dates in the timezone of the limit; a week starts on Monday.
- A window that crosses midnight belongs to the date it opened, for the day, the week and the month.
- `reserved + confirmed` never passes the ceiling in `enforce`, except by a confirm that came late or with a higher amount, and by an approval over a limit that asks for review. `mamori_limit_overrun_ratio` shows how far.

## Decisions

| Status | Same key and request again | `confirm` | `release` |
|---|---|---|---|
| `reserved` | same answer | `confirmed` | `released` |
| `in_review` | same answer | refused | refused, until the deadline |
| `denied` | same answer | refused | refused |
| `confirmed` | `settled` | same answer | refused |
| `released` | evaluated again, `attempt` + 1 | refused | same answer |
| `expired` | evaluated again, `attempt` + 1 | `confirmed`, `late` (never after a review) | same answer |

- A decision past `expires_at` behaves as `expired` before the worker gets to it. Until then its limits stay taken, which errs to the safe side.
- The same key with another request is refused. A key belongs to the client that sent it, and only that client confirms, releases or reads the outcome.
- A `deny` or a `review` reserves nothing.
- In `advisory` the outcome is always `allow`, the verdict tells the truth and the limits count past their ceiling. In `off` nothing is evaluated or counted.
- A decision, a confirm, a release or the answer to a review that takes more than 200 ms (`MAMORI_DECISION_TIMEOUT`) is given up and answers `503` `KUMI-0015`. Repeating it is safe.
- A confirm counts in the period the decision was made in, with the real amount.

## Reviews

- Only a person answers a review, with a reason, before its deadline: `review_expires_in` of the policy version, 24 hours by default. The deadline is a refusal, and the event says `expired`.
- An approval turns the decision into `reserved` with `outcome` `allow`; the verdict stays `review`. It holds the limits for the `expires_in` of the request and at least 24 hours, since the caller learns of it later.
- An approval evaluates the version and the moment of the attempt again, so it counts in the period of the decision. It goes past the ceiling of a limit that asks for review and never past one that denies: then the review stays open.
- A refusal is `denied`, and repeating the request does not open it again.
- Who started the transaction does not approve it, when the request has the initiator with the id Kagi gives the person. They may refuse it.
- The same answer of the same person is a repeat. Any other answer to an answered review is refused.

## Simulations

- A simulation copies the draft when it is asked for, at the revision the person read, and changes no decision, counter or limit.
- It goes through the recorded requests of one context in the order things happened. A release, an expiry or a confirm changes its counters when it did in real life, with the real amount.
- A transaction the app was never told to go on with is taken as done in full: nobody knows what the app would have done.
- In `enforce` mode what the draft denies uses no limit, and what it sends to review uses them only if a person approved it at the time. In `advisory` mode everything counts.
- It reads before the period, as far back as the longest period of the limits, only to fill the counters.
- Only the last attempt of a request is recorded, and only while the request is kept. The report compares verdicts, never what a person answered.
- A tenant has one simulation open. One that needs more than a million counters fails as `too_large`. One whose process stopped starts over when its lease of 5 minutes ends, up to 5 times.
- A report shows transactions, so reading it needs `mamori:decisions:read`.

## Data

- The full request and the reservations of a decision are deleted after 90 days (`MAMORI_REQUEST_RETENTION`), once it is not open. The decision stays.
- A counter is deleted 40 days after its period started, once nothing is reserved in it.
- No event has the accounts, the initiator or the metadata of a request. The reason of a review goes only to the audit trail, never to `mamori.review.v1`. `mamori.decision.v1` has only `deny` and `review`.
