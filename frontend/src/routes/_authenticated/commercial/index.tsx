// 职责: 定义管理员商业化运营后台路由 (/commercial)，仅系统 Owner 可进入，用 ?tab= 深链到具体标签页。
// 关联文件:
//   frontend/src/features/commercial/admin/index.tsx
//   frontend/src/features/commercial/admin/utils.ts
//   frontend/src/components/route-guard.tsx
//   internal/commercial/handlers.go
import { createFileRoute } from '@tanstack/react-router';
import { RouteGuard } from '@/components/route-guard';
import CommercialAdminConsole from '@/features/commercial/admin';
import { isAdminTab, type AdminTab } from '@/features/commercial/admin/utils';

// The backend serves /admin/commercial/manage/* to the owner only (requireOwner), whatever the scopes.
export const Route = createFileRoute('/_authenticated/commercial/')({
  component: () => (
    <RouteGuard requireSystemOwner>
      <CommercialAdminConsole />
    </RouteGuard>
  ),
  validateSearch: (search: Record<string, unknown>): { tab?: AdminTab } => (isAdminTab(search.tab) ? { tab: search.tab } : {}),
});
