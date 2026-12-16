# Upstream Sync & Maintenance Runbook (`looplj/axonhub`)

This project is built on **`looplj/axonhub`** (Apache-2.0; the `llm/` module is LGPL-3.0-only). Commercial capabilities are kept apart from AxonHub's code as far as possible, so pulling upstream protocol and performance updates conflicts only at a known set of hook seams.

## Branch & Remote Convention

- `upstream` -> `https://github.com/looplj/axonhub.git` (read-only upstream tracking; its default branch is `unstable`)
- `main` -> our commercial distribution branch

## Isolation Boundaries

| Area | Location | Upstream Conflict Risk |
| --- | --- | --- |
| Commercial Go backend | `internal/commercial/**` | None (own package) |
| Commercial SQL tables | `commercial_*` tables created by the versioned migrations in `internal/commercial/migrations.go` and `store_*.go` | None (they are not Ent schemas) |
| Commercial frontend | `frontend/src/features/commercial/**`, `frontend/src/config/brand.ts` | None (own feature folder) |
| Commercial i18n | `frontend/src/locales/en/commercial.json`, `frontend/src/locales/zh-CN/commercial.json` | None (loaded by `import.meta.glob`) |
| Production deploy stack | `deploy/commercial/**`, `docs/commercial/**` | None |
| Hook seams in AxonHub code | Grouped by purpose in [DESIGN_SPEC.md section 2](DESIGN_SPEC.md#upstream-touchpoints); every changed file is listed in [MODIFIED_UPSTREAM_FILES.md](../MODIFIED_UPSTREAM_FILES.md) | Expect conflicts there: config, startup wiring, auth and sessions, scopes, the Ent privacy policies of `request_execution.go`, `channel_probe.go` and `provider_quota_status.go`, GraphQL, initialization, the outbound guard in `llm/httpclient`, branding and release files |

## Syncing Upstream Releases

```bash
# 1. Fetch latest upstream commits/tags
git fetch upstream --tags

# 2. Create a sync branch
git checkout -b sync/upstream-$(date +%Y%m%d)

# 3. Merge the target upstream release tag (or upstream/unstable)
git merge upstream/unstable

# 4. If generated code under internal/ent/ or internal/server/gql/ conflicts, resolve the schema files only, then regenerate it
make generate

# 5. Verify backend + commercial unit & race tests (llm/ is a separate module)
make test-backend-all
(cd llm && GOTOOLCHAIN=auto go test ./...)

# 6. Verify frontend routes, i18n, unit tests, typecheck, lint & build
(cd frontend && pnpm exec tsr generate && ./src/locales/check_translation_keys.sh && pnpm test:unit && pnpm exec tsc --noEmit -p tsconfig.app.json && pnpm exec tsc --noEmit -p tsconfig.node.json && pnpm lint && pnpm vite build)

# 7. Regenerate the list of modified upstream files and commit it with the merge
scripts/list-modified-upstream-files.sh --markdown > docs/MODIFIED_UPSTREAM_FILES.md
```

The script compares `HEAD` with its merge base on `upstream/main`, or on `upstream/HEAD` when there is no `upstream/main`; pass another ref as an argument (for example `scripts/list-modified-upstream-files.sh --markdown upstream/unstable`). It lists only files that exist upstream and differ here, not files added by this project.

If a sync causes regressions after merging, revert the merge commit on a new branch (`git revert -m 1 <merge-sha>`) rather than force-pushing, and restore the pre-upgrade database backup if new migrations ran (see `DEPLOYMENT.md` section 6).

## License Compliance

- Retain `LICENSE` and `NOTICE` at the repository root in all source distributions, container images and binary releases. Release archives and images also ship `docs/MODIFIED_UPSTREAM_FILES.md`, `llm/LICENSE`, `llm/COPYING` (the GPLv3 text that the LGPL-3.0 builds on), `llm/bedrock/NOTICE` and `frontend/NOTICE` (`.goreleaser.yml`, `Dockerfile`).
- When upstream adds a NOTICE entry, merge it into the AxonHub part of `NOTICE` unchanged.
- Apache-2.0 §4(b) asks modified files to carry prominent notices. `NOTICE` points to `docs/MODIFIED_UPSTREAM_FILES.md`, which lists them; regenerate it before every release (step 7 above) instead of editing headers of upstream files.
- `llm/` is LGPL-3.0: changes to it stay under the LGPL, and distributing the statically linked binary or image obliges you to provide the `llm/` source, including changes, and the means to relink (see the README license section).
- All commercial customizations are copyright their respective authors and remain separated in `internal/commercial/` and `frontend/src/features/commercial/`.
