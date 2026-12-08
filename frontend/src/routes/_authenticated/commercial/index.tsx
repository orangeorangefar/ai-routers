// 职责: 定义管理员商业化运营后台路由 (/commercial)。
// 关联文件:
//   frontend/src/features/commercial/admin/index.tsx

import { createFileRoute } from '@tanstack/react-router';
import CommercialAdminConsole from '@/features/commercial/admin';

export const Route = createFileRoute('/_authenticated/commercial/')({
  component: CommercialAdminConsole,
});
