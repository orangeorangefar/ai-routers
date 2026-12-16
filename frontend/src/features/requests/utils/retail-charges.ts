// 职责: 按请求 ID 批量读取用户侧扣费接口（/admin/commercial/charges?request_ids=），并按请求汇总成零售扣费。
// 关联文件:
//   frontend/src/features/requests/data/retail-charges.ts
//   internal/commercial/handlers_billing.go
//   internal/commercial/store_user_charges.go
// 注意事项:
//   接口每次最多接受 200 个请求 ID，超出返回 400；列表页大小可以通过 URL 调到 200 以上，所以要分批。
//   本文件不能使用 @/ 别名导入，node --test 直接加载它。

export interface UserChargeItem {
  request_id: number;
  retail_charge_micro: number;
  estimated: boolean;
}

export interface UserChargesPage {
  items: UserChargeItem[];
}

export interface RetailCharge {
  micro: number;
  estimated: boolean;
}

export const CHARGES_MAX_REQUEST_IDS = 200;

// Fetches the charges of requestIds in batches the endpoint accepts and sums every charge of a request (a usage
// settlement and a per-call charge never both count, the backend already drops one).
export async function collectRetailCharges(
  fetchCharges: (requestIds: number[]) => Promise<UserChargesPage>,
  requestIds: readonly number[]
): Promise<Map<number, RetailCharge>> {
  const batches: number[][] = [];
  for (let start = 0; start < requestIds.length; start += CHARGES_MAX_REQUEST_IDS) {
    batches.push(requestIds.slice(start, start + CHARGES_MAX_REQUEST_IDS));
  }
  const pages = await Promise.all(batches.map((batch) => fetchCharges(batch)));

  const byRequest = new Map<number, RetailCharge>();
  for (const { items } of pages) {
    for (const item of items) {
      if (!item.request_id) {
        continue;
      }
      const prev = byRequest.get(item.request_id);
      byRequest.set(item.request_id, {
        micro: (prev?.micro ?? 0) + item.retail_charge_micro,
        estimated: Boolean(prev?.estimated || item.estimated),
      });
    }
  }
  return byRequest;
}
