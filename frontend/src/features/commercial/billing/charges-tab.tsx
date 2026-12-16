// 职责: 调用扣费明细（每次 API 调用的零售扣费及套餐/钱包各付多少），以及网关拒绝调用时各错误码的含义与处理办法。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/errors.ts
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   明细按后端的额度时区（quota_timezone）切日，区间文案要带上时区。
//   网关错误文案复用 commercial.apiErrors.codes，与调用方实际收到的 code 保持一致。
import { useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Badge } from '@/components/ui/badge';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { commercialUserApi, formatUSD } from '../api';
import { formatDateTime } from '../dates';
import { Pager, StatusRow } from './parts';

const RANGES = [7, 30, 90] as const;
const PAGE_SIZE = 50;

/** What the API gateway answers when it refuses a call, in the order users usually meet them. */
const GATEWAY_ERRORS = [
  [402, 'insufficient_balance'],
  [402, 'wallet_in_debt'],
  [429, 'too_many_inflight'],
  [429, 'rate_limit_exceeded'],
  [429, 'daily_spend_cap_exceeded'],
  [403, 'model_not_priced'],
  [403, 'account_disabled'],
  [400, 'content_blocked'],
  [400, 'invalid_request_body'],
  [400, 'max_charge_per_call_exceeded'],
  [503, 'service_unavailable'],
  [503, 'billing_currency_unsupported'],
] as const;

export function ChargesTab() {
  const { t, i18n } = useTranslation();
  const [days, setDays] = useState<number>(30);
  const [page, setPage] = useState(0);
  const query = useQuery({
    queryKey: ['commercial', 'charges', days, page],
    queryFn: () => commercialUserApi.listCharges(days, PAGE_SIZE, page * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const data = query.data;
  const items = data?.items ?? [];

  return (
    <div className='space-y-6'>
      <Card>
        <CardHeader className='flex flex-col justify-between gap-3 sm:flex-row sm:items-start'>
          <div className='space-y-1.5'>
            <CardTitle>{t('commercial.billing.charges.title')}</CardTitle>
            <CardDescription>
              {t('commercial.billing.charges.subtitle')}
              {data && ` ${t('commercial.billing.charges.range', { from: data.from, to: data.to, zone: data.quota_timezone })}`}
            </CardDescription>
          </div>
          <Select
            value={String(days)}
            onValueChange={(v) => {
              setDays(Number(v));
              setPage(0);
            }}
          >
            <SelectTrigger size='sm' className='w-36' aria-label={t('commercial.billing.charges.rangeLabel')}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {RANGES.map((d) => (
                <SelectItem key={d} value={String(d)}>
                  {t('commercial.billing.charges.lastDays', { days: d })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </CardHeader>
        <CardContent>
          <div className='overflow-x-auto rounded-md border'>
            <table className='w-full min-w-[720px] text-left text-sm'>
              <thead className='bg-muted/50 border-b text-xs'>
                <tr>
                  <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.charges.time')}</th>
                  <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.charges.model')}</th>
                  <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.charges.kind')}</th>
                  <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.charges.charge')}</th>
                  <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.charges.fromPlan')}</th>
                  <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.charges.fromWallet')}</th>
                </tr>
              </thead>
              <tbody className='divide-y'>
                <StatusRow query={query} colSpan={6} isEmpty={!items.length} emptyText={t('commercial.billing.charges.empty')} />
                {items.map((c) => (
                  <tr key={`${c.type}-${c.id}`} data-testid='charge-row'>
                    <td className='text-muted-foreground px-3 py-2.5 text-xs whitespace-nowrap'>{formatDateTime(c.created_at, i18n.language)}</td>
                    <td className='max-w-56 truncate px-3 py-2.5 font-mono text-xs' title={c.model}>
                      {c.model || '—'}
                    </td>
                    <td className='px-3 py-2.5 text-xs whitespace-nowrap'>
                      {t(`commercial.billing.charges.kinds.${c.type}`)}
                      {c.estimated && (
                        <Badge variant='outline' className='ml-1.5' title={t('commercial.billing.charges.estimatedHint')}>
                          {t('commercial.billing.charges.estimated')}
                        </Badge>
                      )}
                    </td>
                    <td className='px-3 py-2.5 text-right font-mono text-xs font-medium tabular-nums'>{formatUSD(c.retail_charge_micro, 6)}</td>
                    <td className='px-3 py-2.5 text-right font-mono text-xs tabular-nums'>{formatUSD(c.plan_paid_micro, 6)}</td>
                    <td className='px-3 py-2.5 text-right font-mono text-xs tabular-nums'>{formatUSD(c.wallet_paid_micro, 6)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <Pager page={page} pageSize={PAGE_SIZE} total={data?.total ?? 0} onPage={setPage} />
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{t('commercial.billing.gatewayErrors.title')}</CardTitle>
          <CardDescription>{t('commercial.billing.gatewayErrors.subtitle')}</CardDescription>
        </CardHeader>
        <CardContent>
          <dl className='divide-y rounded-md border text-sm'>
            {GATEWAY_ERRORS.map(([status, code]) => (
              <div key={code} className='grid gap-1 px-3 py-2.5 sm:grid-cols-[13rem_1fr] sm:gap-4'>
                <dt className='font-mono text-xs'>
                  <span className='text-muted-foreground'>{status}</span> {code}
                </dt>
                <dd className='text-muted-foreground text-sm'>{t(`commercial.apiErrors.codes.${code}`)}</dd>
              </div>
            ))}
          </dl>
        </CardContent>
      </Card>
    </div>
  );
}
