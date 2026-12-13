# Upstream Sync & Maintenance Runbook (`looplj/axonhub`)

This project is built on **`looplj/axonhub`** (Apache-2.0) with commercial capabilities strictly isolated to minimize merge conflicts when pulling upstream protocol and performance updates.

## Branch & Remote Convention

- `upstream` -> `https://github.com/looplj/axonhub.git` (read-only upstream tracking)
- `main` -> Our commercial distribution branch

## Isolation Boundaries

| Area | Location | Upstream Conflict Risk |
| --- | --- | --- |
| Commercial Go backend | `internal/commercial/**` | Zero (isolated package) |
| Commercial SQL tables | `commercial_*` tables managed by `internal/commercial/store.go` | Zero (does not modify `internal/ent/` generated ORM code) |
| Commercial frontend | `frontend/src/features/commercial/**`, `frontend/src/config/brand.ts` | Zero (isolated feature folder) |
| Commercial i18n | `frontend/src/locales/en/commercial.json`, `frontend/src/locales/zh-CN/commercial.json` | Zero (auto-merged by `import.meta.glob`) |
| Production deploy stack | `deploy/commercial/**`, `docs/commercial/**` | Zero |
| Core hook seams | `conf/conf.go`, `internal/server/db/ent.go`, `internal/server/biz/usage_log.go`, `internal/server/server.go`, `internal/server/routes.go`, `internal/server/static/embed.go` | Minimal (<10 lines each) |

## Syncing Upstream Releases

```bash
# 1. Fetch latest upstream commits/tags
git fetch upstream --tags

# 2. Create a sync branch
git checkout -b sync/upstream-$(date +%Y%m%d)

# 3. Merge target upstream release tag (or upstream/unstable)
git merge upstream/unstable

# 4. Verify backend + commercial unit & race tests
GOTOOLCHAIN=auto go test -race ./internal/commercial/... ./internal/server/...

# 5. Verify frontend i18n + build
cd frontend
./src/locales/check_translation_keys.sh
pnpm vite build
```

## License Compliance

- Retain `LICENSE` and `NOTICE` files at the repository root in all source distributions, container images, and binary releases. Release archives and images also ship `llm/LICENSE`, `llm/bedrock/NOTICE` and `frontend/NOTICE` (`.goreleaser.yml`, `Dockerfile`).
- When upstream adds a NOTICE entry, merge it into the AxonHub part of `NOTICE` unchanged.
- `llm/` is LGPL-3.0: distributing the statically linked binary or image obliges you to provide the `llm/` source, including changes, and the means to relink (see the README license section).
- All commercial customizations are copyright their respective authors and remain cleanly separated in `internal/commercial/` and `frontend/src/features/commercial/`.
