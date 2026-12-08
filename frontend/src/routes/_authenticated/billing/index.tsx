// 职责: 定义用户端钱包、充值、订阅套餐、兑换码与邀请返佣中心路由 (/billing)。
// 关联文件:
//   frontend/src/features/commercial/billing/index.tsx

import { createFileRoute } from '@tanstack/react-router';
import BillingConsole from '@/features/commercial/billing';

export const Route = createFileRoute('/_authenticated/billing/')({
  component: BillingConsole,
});
