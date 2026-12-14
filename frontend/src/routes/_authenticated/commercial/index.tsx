// 职责: 定义管理员商业化运营后台路由 (/commercial)，用 ?tab= 深链到具体标签页。
// 关联文件:
//   frontend/src/features/commercial/admin/index.tsx
//   frontend/src/features/commercial/admin/utils.ts

import { createFileRoute } from '@tanstack/react-router';
import CommercialAdminConsole from '@/features/commercial/admin';
import { isAdminTab, type AdminTab } from '@/features/commercial/admin/utils';

export const Route = createFileRoute('/_authenticated/commercial/')({
  component: CommercialAdminConsole,
  validateSearch: (search: Record<string, unknown>): { tab?: AdminTab } => (isAdminTab(search.tab) ? { tab: search.tab } : {}),
});
