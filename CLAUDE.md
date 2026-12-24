# This file

Only commands, code conventions and traps that the code does not show. What the product does, and why, goes in
`docs/domain-rules.md` or in an ADR, never here. Read `docs/domain-rules.md` before changing behavior. A new line here
must name something an agent would get wrong without it.

# Commands

- Every push to `develop` that changes more than Markdown needs `make pre-push` green, after `git pull --rebase`. If `develop` moved during the run, rebase, and repeat it only when the new commits touch code that your change uses or changes. It runs what the CI runs plus the Docker suites. The CI does not run those, so a push without it can break `develop` with no red check. Never add a `push` or `pull_request` trigger to `integration.yml`: Actions minutes are limited.
- `make contract-gate` (in `pre-push`) refuses a commit that breaks the contract without a reason. Say it in the last lines of that commit's message, as `Api-Breaking: <reason>`, and never only to get past the check: first ask whether the break was meant.
- `make vuln` (govulncheck) and `make secrets` (gitleaks on the commits out of `develop`) are part of `pre-push`. In a container that blocks vuln.go.dev, build the database from the module `golang.org/x/vulndb` (`cmd/indexdb` over `data/osv`) and set `VULN_DB=file://<dir>`. A false positive of gitleaks gets `gitleaks:allow` on its line.
- Build: `make build` (`bin/core-mamori`). `make build-dev` adds `-tags kumi_dev`, the only build that trusts dev license keys.
- Unit tests: `make test`. One test: `go test ./internal/decision/... -run TestName -count=1`.
- Integration: `make test-integration` (Testcontainers with Postgres and Redpanda; needs Docker; `-tags integration`).
- Load: `make test-load` (tags `integration,load`; the `load` workflow runs it by hand). It turns `fsync` on, which Testcontainers turns off: a number measured without it is wrong.
- Lint: `make lint` runs gofmt, `go vet`, golangci-lint, `migrate-lint` (Squawk) and `api-lint` (vacuum).
- Contract: `make openapi` rewrites `api/openapi/mamori.v1.yaml` and the access matrix `api/openapi/mamori.v1.access.csv` from the code. Commit the diff.
- Run locally: `make run` with `KUMI_DEV_HOST` set. It issues the dev license with `make dev-license`, which needs `tools` and `libs` cloned next to this repo.

# Conventions

- The contract is code-first (huma). Operations live in `internal/*/httpapi/operations.go`, bodies in `types.go` beside them, `MAMORI-*` codes in `internal/errcodes`. Never hand edit `api/openapi/mamori.v1.yaml`. `TestCommittedSpecIsWhatTheCodeServes` fails when it drifts.
- `command` and `query` are separate packages over one database. There is no projection: a decision reads the counter it changes in the same transaction.
- `decision` uses `policy` only through `internal/policy/policyapi`. `simulation` uses the other two through `policyapi` and `decisionapi`, and none of them knows it. `depguard` refuses the rest.
- A new scope goes in `internal/platform/httpkit/scopes.go`. A route without exactly one declared scope fails `TestScopeBlockDeclaresExactlyTheScopesTheRoutesRequire`. Give it its `callers` and `tenant` (ADR 42). `kumi-auth` decides who calls: never compare the tenant, the client or the amr of a token in Go (`TestOnlyKumiAuthTellsCallersApart`). SQL matches the client that owns a decision. `readService` only says whose contexts a request may use.
- An operation of `mamori:decisions:write` needs a `ServiceReason`, and its answer goes in `TestTheKuraGetsNoDataOfTheCustomer`, which proves it.
- A new status or move goes in `transitions` of `internal/decision/domain`, never in an `if` of a use case.
- A transaction locks the decision before the counters, and writes counters in the order of `domain.SortReservations`. Another order deadlocks.
- Counter sums are checked by subtracting from the ceiling, in Go and in SQL. An addition can overflow `bigint`.
- Commit subjects start with `mamori: `.
- huma skips an embedded input struct that is not exported, so its parameters are never read and the route answers 404. Export it, as `DecisionPath` and `PolicyPath`. `make api-lint` catches a missing path parameter.

# Migrations

- goose SQL in `migrations/mamori`, embedded in the binary. Expand and contract only, no `Down`. A `squawk-ignore` needs a `-- reason:` line right above it.
- Every table with `tenant_id` has `FORCE ROW LEVEL SECURITY` and the `NULLIF(current_setting('kumi.tenant_id', true), '')::uuid` policy.

# Gotchas

- `go.mod` requires the libs by published version, with no `replace`. Bump them with tools `scripts/release/libs-bump.sh <version>`; try an unreleased libs change from a `go.work` outside the repos. CI uses `GOWORK=off`.
- `github.com/google/cel-go` stops at v0.31.0: later versions are published as `cel.dev/cel-go`.
- `make lint` includes `mk/api.mk` from `../../tools/kumi-apitools` or clones it into `~/.cache/kumi`. The first run needs network.
- The workers need `MAMORI_JOBS_DATABASE_URL`, a role different from `DATABASE_URL`. `migrate` refuses superuser, `BYPASSRLS` or table-owner roles.
- Mamori never creates Kafka topics. They come from the environment provisioning.
- With `TENANCY_FEED=file` the license carries the hash of the exact bytes of `config/tenants.json` (ADR 39). Run `make dev-license` again after a change.
- A change of what `Limit.buildKey` hashes makes every counter in use start from zero.
