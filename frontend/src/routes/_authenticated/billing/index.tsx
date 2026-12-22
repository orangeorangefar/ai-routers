// 职责: 定义用户端钱包、充值、订阅套餐、订单、调用明细、兑换码与邀请返佣中心路由 (/billing)。
// 关联文件:
//   frontend/src/features/commercial/billing/index.tsx
// 注意事项:
//   支付网关付款后回跳 /billing?order=<订单号>，search 里的 order 决定页面打开哪张订单。
import { createFileRoute } from '@tanstack/react-router';
import BillingConsole from '@/features/commercial/billing';

export const Route = createFileRoute('/_authenticated/billing/')({
  validateSearch: (search: Record<string, unknown>): { order?: string } =>
    typeof search.order === 'string' && search.order ? { order: search.order } : {},
  component: BillingConsole,
});
