// 职责: 把用户侧扣费接口（/admin/commercial/charges）的分页结果按请求 ID 汇总成零售扣费，并算出查询的日期窗口。
// 关联文件:
//   frontend/src/features/requests/data/retail-charges.ts
//   internal/commercial/handlers_billing.go
//   internal/commercial/store_user_charges.go
//   internal/commercial/store_reports.go
// 注意事项:
//   接口只按 quota_timezone 的整天筛选，时区可能和浏览器不同，所以窗口两端各多放一天；跨度不能超过 366 天。
//   接口不能按请求 ID 查，每页最多 200 条、按时间倒序，所以要翻页直到越过最早那条请求。
//   本文件不能使用 @/ 别名导入，node --test 直接加载它。

export interface UserChargeItem {
  request_id: number;
  created_at: string;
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

export const CHARGES_PAGE_SIZE = 200;
// ponytail: at most 5 pages (1000 charges) per window; older rows of very busy days show no charge.
// A request_id filter on the endpoint would remove the paging.
export const CHARGES_MAX_PAGES = 5;

const DAY_MS = 86_400_000;
const MAX_WINDOW_DAYS = 366;

function localDay(ms: number): string {
  const d = new Date(ms);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

export function chargesWindow(oldestMs: number, newestMs: number): { from: string; to: string } {
  const toMs = newestMs + DAY_MS;
  const fromMs = Math.max(oldestMs - DAY_MS, toMs - (MAX_WINDOW_DAYS - 1) * DAY_MS);
  return { from: localDay(fromMs), to: localDay(toMs) };
}

// Sums every charge of a request (a usage settlement and a per-call charge never both count, the
// backend already drops one) and stops once a page reaches past the oldest request shown.
export async function collectRetailCharges(
  fetchPage: (offset: number) => Promise<UserChargesPage>,
  oldestMs: number
): Promise<Map<number, RetailCharge>> {
  const byRequest = new Map<number, RetailCharge>();
  for (let page = 0; page < CHARGES_MAX_PAGES; page++) {
    const { items } = await fetchPage(page * CHARGES_PAGE_SIZE);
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
    const last = items[items.length - 1];
    if (items.length < CHARGES_PAGE_SIZE || !last || Date.parse(last.created_at) < oldestMs) {
      break;
    }
  }
  return byRequest;
}
