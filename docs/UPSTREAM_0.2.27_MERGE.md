# Upstream 0.2.27 integration

Fork baseline: `aec3ac105b08458d0df5ef719e692ab5f0f4f16e`
(`0.2.21-custom.1`). Upstream release:
`v0.2.27`, `4f41f253f4422753ce7ba16f7ad7ab5d0bdf05e5`.
The application VERSION is `0.2.27-custom.1`; no release tag or production
deployment is part of this integration.

## Selected upstream patches

Only these changes after the release are included, using their merge commits
with first-parent cherry-picks and upstream provenance in each commit:

- [#9250](https://github.com/Wei-Shaw/sub2api/pull/9250),
  `f8c9792d7b9d385ccec60fd3f8651753104d4722`: DOMPurify security update;
  the committed lockfile resolves 3.5.1.
- [#9269](https://github.com/Wei-Shaw/sub2api/pull/9269),
  `8cd45b9990521fbf343bc9eb0dfbd40b76b0ad81`: vue-i18n and its compiler
  dependencies updated to 11.4.25.
- [#9252](https://github.com/Wei-Shaw/sub2api/pull/9252),
  `cd412f6c099603edcbc7cdce3cd9ab58b801c287`: skip futile same-account
  overload retries when Retry-After exceeds the attempt budget.

Other post-release main changes, including cross-platform account-pool
restructuring, are outside this integration.

## Preserved fork behavior and merge resolutions

The upstream release changes 806 files from v0.2.21; 92 paths were also changed
by the fork. Eight files required manual conflict resolution:

- VERSION carries the custom version rather than the upstream version alone.
- Generated service assembly uses the new per-user billing lane combiner and
  retains the persistent gateway cache and user-account-policy injection.
- Usage trend queries retain session filters while incorporating the upstream
  correction that separates actual user charges from account costs.
- API-key authentication retains user/account policy context and establishes
  the new authenticated header-override scope.
- Scheduler failure classification excludes both unsupported search endpoints
  and upstream request-compatibility failures from account health penalties.
- WS ingress retains dynamic access checks, complete assistant replay and
  continuity binding commits while enforcing upstream replay-memory limits.
- Usage table tests cover both session navigation and the new username column.
- Channel forms retain requested-model billing defaults and add the upstream
  response-model visibility option.

Persistent model-scoped account bindings, encrypted compaction checkpoints,
bounded recovery, dynamic account revocation, standalone-search capability
isolation, Chinese diagnostics and usage/session tracing remain in place.
Default billing continues to use the original requested model; explicit
channel_mapped, upstream and response_model settings remain effective.

The release's conflicting-field rejection is retained for HTTP request bodies,
multipart forms and WS frames, including BOM normalization and nested/case
variant duplicate fields. This incorporates GHSA-p3r4-jcm3-2hph protection.

The release also changes its version workflow: VERSION must match before a
release tag is created, and the old post-release sync-version-file job is
removed. The fork's GitHub-hosted build, simple release and digest deployment
policies remain in effect.

## Database changes

All 306 SQL files present in the fork baseline remain byte-identical. Three
upstream migrations are added, for a total of 309; the four fork migrations
have no filename collisions:

- `251_group_force_openai_ultrafast.sql`: a group flag, default false.
- `252_channel_pricing_ultrafast_multiplier.sql`: a nullable positive multiplier.
- `251_group_usage_rollup_nonblocking_build.sql`: rollup retention/build state,
  updated database functions, FOR KEY SHARE locking and a five-second lock timeout.

No old migration is renamed or rewritten. Database-function and concurrency
changes still require execution on a restored production copy and explicit
rollback-compatibility assessment before a production deployment.

## Validation

Local lightweight checks passed: all 12 release-matrix tests, release shell
syntax, Compose security/simple-mode/gateway-environment checks, runtime resource
checks and the Caddy cache/SSE policy check. Compiling and full test runs use
GitHub-hosted runners as required by AGENTS.md.

A new WS HTTP-bridge regression exercises continuity with complete assistant
history across turns, and memory overflow causing a 1013 close without sending
a continuation with missing history. Existing suites cover requested-model
charges, explicit billing sources, account policies, checkpoint recovery,
conflicting request fields and the selected Retry-After patch.

Completed on 2026-12-07:

- Full [CI](https://github.com/hlj11111/sub2api/actions/runs/47737119168)
  passed for `4e39f94f9e6df753ee484b45140fcc131c3a20e3`: frontend,
  release helpers, shell checks, golangci-lint, backend unit tests and integration
  tests.
- [Security Scan](https://github.com/hlj11111/sub2api/actions/runs/47737119181)
  passed for the same commit.
- The [simple amd64 dry-run build](https://github.com/hlj11111/sub2api/actions/runs/47735795739)
  passed for `b24e92b0a99fe7206d33548ca2ff79b2fddf9607`, using
  `simple_release=true` and `dry_run=true`. Subsequent changes through the tested
  CI commit affect only test files and this document; application and build
  inputs are identical. No release or image was published.

The final validation-record commit changes only this document. Production
remains on `0.2.21-custom.1`; no production migrations, backup/restore exercises
or service switching were performed as part of this code upgrade.

## Deployment acceptance notes

Review changed Ultra Fast multipliers and Gemini 4 Argon/Carbon reference prices
before deployment. Pre-output reset retries can duplicate upstream charges if
the first attempt was already accepted. Enabling moderation-exempt accounts
changes the point at which moderation runs and how reserved limits are consumed.

Open community reports [#9267](https://github.com/Wei-Shaw/sub2api/issues/9267)
and [#9273](https://github.com/Wei-Shaw/sub2api/issues/9273) describe zero/missing
usage under nonstandard response headers or interrupted long streams. They
have not been reproduced by this integration. These scenarios remain deployment
acceptance targets rather than claims that every billing issue is resolved.
