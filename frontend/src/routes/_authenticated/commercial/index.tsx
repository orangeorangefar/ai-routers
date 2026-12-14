// 职责: 定义管理员商业化运营后台路由 (/commercial)，仅系统 Owner 可进入。
// 关联文件:
//   frontend/src/features/commercial/admin/index.tsx
//   frontend/src/components/route-guard.tsx
//   internal/commercial/handlers.go
import { createFileRoute } from '@tanstack/react-router';
import { RouteGuard } from '@/components/route-guard';
import CommercialAdminConsole from '@/features/commercial/admin';

// The backend serves /admin/commercial/manage/* to the owner only (requireOwner), whatever the scopes.
export const Route = createFileRoute('/_authenticated/commercial/')({
  component: () => (
    <RouteGuard requireSystemOwner>
      <CommercialAdminConsole />
    </RouteGuard>
  ),
});
