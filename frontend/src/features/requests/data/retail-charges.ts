// 职责: 为请求列表和请求详情按请求 ID 读取当前用户的零售扣费，替代商业模式下对租户屏蔽的上游成本。
// 关联文件:
//   frontend/src/features/requests/utils/retail-charges.ts
//   frontend/src/features/requests/components/retail-charge.tsx
//   frontend/src/hooks/use-tenant.ts
//   internal/commercial/handlers_billing.go
// 注意事项:
//   接口只返回登录用户自己的扣费；项目里其他成员的请求查不到，显示为无扣费。
//   不要把这个调用挪进 features/commercial/api.ts，那个文件归商业用户侧页面维护。
import { useQuery } from '@tanstack/react-query';
import { apiRequest } from '@/lib/api-client';
import { extractNumberIDAsNumber } from '@/lib/utils';
import { collectRetailCharges, type RetailCharge, type UserChargesPage } from '../utils/retail-charges';

export type { RetailCharge };

export function useRetailCharges(rows: ReadonlyArray<{ id: string }>, enabled: boolean) {
  const requestIds = rows.map((row) => extractNumberIDAsNumber(row.id)).filter((id) => Number.isInteger(id) && id > 0);

  return useQuery({
    queryKey: ['commercial', 'my-charges', requestIds],
    queryFn: () =>
      collectRetailCharges(
        (ids) => apiRequest<UserChargesPage>(`/admin/commercial/charges?request_ids=${ids.join(',')}`, { requireAuth: true }),
        requestIds
      ),
    enabled: enabled && requestIds.length > 0,
    staleTime: 30_000,
    retry: false,
  });
}

export function retailChargeOf(charges: Map<number, RetailCharge> | undefined, requestId: string): RetailCharge | undefined {
  return charges?.get(extractNumberIDAsNumber(requestId));
}
