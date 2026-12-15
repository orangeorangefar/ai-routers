// 职责: 运营概览：按所选区间展示收入、已知/未知成本、估算扣费、退款、没收余额与赠送支出等 KPI，每日图表、模型排行和全量 CSV 导出。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   internal/commercial/models.go
//   frontend/src/features/commercial/admin/hooks.ts
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   KPI 全部取 totals（区间内）；用户数、钱包余额、有效订阅是当前值，卡片上要注明。
//   CSV 走后端 /manage/reports/export 的全量导出，不是导出当前页面数据。
import { useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { Download } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Bar, BarChart, CartesianGrid, Legend, ResponsiveContainer, Tooltip, XAxis, YAxis, type TooltipValueType } from 'recharts';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { formatUSD, MICRO_USD_PER_USD, microToUSD } from '../api';
import { adminApi, type ReportRange } from './admin-api';
import { downloadBlob, useAdminErrors } from './hooks';
import { QueryBlock, QueryRows } from './shared';
import { reportExportIncomplete } from './utils';

const PRESETS = [7, 30, 90];

const tooltipStyle = {
  backgroundColor: 'var(--background)',
  borderColor: 'var(--border)',
  borderRadius: 'var(--radius)',
  color: 'var(--foreground)',
  fontSize: '12px',
};

const axisTick = { fontSize: 11, fill: 'var(--muted-foreground)' };

// The chart plots dollars; formatUSD takes micro-USD.
const formatTooltipValue = (value: TooltipValueType | undefined) => formatUSD(Number(value ?? 0) * MICRO_USD_PER_USD, 2);

export function OverviewTab() {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const [range, setRange] = useState<ReportRange>({ days: 30 });
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');

  const overview = useQuery({
    queryKey: ['commercial-admin', 'overview', range],
    queryFn: () => adminApi.getOverview(range),
  });

  const exportReport = useMutation({
    mutationFn: () => adminApi.downloadReport(range),
    onSuccess: async ({ blob, filename }) => {
      downloadBlob(blob, filename);
      if (reportExportIncomplete(await blob.slice(-64).text())) toast.warning(t('commercialAdmin.overview.exportIncomplete'));
    },
    onError: (e) => toastError(e, t('commercialAdmin.overview.export')),
  });

  const ov = overview.data;
  const f = ov?.totals;
  const chart = (ov?.daily_series ?? []).map((p) => ({
    date: p.date.slice(5),
    revenue: microToUSD(p.revenue_micro),
    cost: microToUSD(p.upstream_cost_micro),
    profit: microToUSD(p.profit_micro),
  }));

  const kpis = f
    ? [
        {
          key: 'revenue',
          value: formatUSD(f.revenue_micro, 2),
          sub: t('commercialAdmin.overview.revenueSplit', { wallet: formatUSD(f.wallet_revenue_micro, 2), plans: formatUSD(f.plan_sales_micro, 2) }),
        },
        { key: 'knownCost', value: formatUSD(f.upstream_cost_micro, 2) },
        {
          key: 'profit',
          value: formatUSD(f.profit_micro, 2),
          sub: t('commercialAdmin.overview.margin', { percent: (ov?.gross_margin_percent ?? 0).toFixed(1) }),
          tone: f.profit_micro < 0 ? 'text-destructive' : 'text-emerald-600 dark:text-emerald-400',
        },
        {
          key: 'unknownCost',
          value: t('commercialAdmin.overview.requestsCount', { count: f.unknown_cost_requests }),
          sub: t('commercialAdmin.overview.atRetail', { amount: formatUSD(f.unknown_cost_retail_micro, 2) }),
          tone: f.unknown_cost_requests > 0 ? 'text-amber-600 dark:text-amber-400' : undefined,
        },
        {
          key: 'estimated',
          value: t('commercialAdmin.overview.requestsCount', { count: f.estimated_charges }),
          sub: t('commercialAdmin.overview.atRetail', { amount: formatUSD(f.estimated_retail_micro, 2) }),
        },
        { key: 'topups', value: formatUSD(f.topup_micro, 2), sub: t('commercialAdmin.overview.paidOrders', { count: f.paid_orders }) },
        { key: 'refunds', value: formatUSD(f.topup_refunds_micro, 2) },
        { key: 'forfeited', value: formatUSD(f.forfeited_micro, 2) },
        { key: 'bonus', value: formatUSD(f.bonus_micro, 2) },
        { key: 'rebates', value: formatUSD(f.rebates_micro, 2) },
        {
          key: 'usageRetail',
          value: formatUSD(f.usage_retail_micro, 2),
          sub: t('commercialAdmin.overview.planQuotaUsed', { amount: formatUSD(f.plan_quota_used_micro, 2), count: f.requests }),
        },
        { key: 'walletLiability', value: formatUSD(ov?.total_wallet_balance_micro, 2), sub: t('commercialAdmin.overview.current') },
        {
          key: 'users',
          value: String(ov?.total_users ?? 0),
          sub: `${t('commercialAdmin.overview.activeSubs', { count: ov?.active_subscriptions ?? 0 })} · ${t('commercialAdmin.overview.current')}`,
        },
      ]
    : [];

  const applyCustom = () => {
    if (from && to && from <= to) setRange({ from, to });
  };

  return (
    <div className='space-y-6'>
      <Card>
        <CardContent className='flex flex-wrap items-end justify-between gap-3'>
          <div className='flex flex-wrap items-end gap-2'>
            {PRESETS.map((d) => (
              <Button
                key={d}
                size='sm'
                variant={'days' in range && range.days === d ? 'default' : 'outline'}
                className='font-mono text-xs'
                onClick={() => setRange({ days: d })}
              >
                {t('commercialAdmin.overview.lastDays', { days: d })}
              </Button>
            ))}
            <div className='flex flex-wrap items-end gap-2'>
              <div className='space-y-1'>
                <Label htmlFor='overview-from' className='text-xs'>
                  {t('commercialAdmin.overview.from')}
                </Label>
                <Input id='overview-from' type='date' className='h-8 w-36' value={from} max={to || undefined} onChange={(e) => setFrom(e.target.value)} />
              </div>
              <div className='space-y-1'>
                <Label htmlFor='overview-to' className='text-xs'>
                  {t('commercialAdmin.overview.to')}
                </Label>
                <Input id='overview-to' type='date' className='h-8 w-36' value={to} min={from || undefined} onChange={(e) => setTo(e.target.value)} />
              </div>
              <Button size='sm' variant={'from' in range ? 'default' : 'outline'} disabled={!from || !to || from > to} onClick={applyCustom}>
                {t('commercialAdmin.overview.apply')}
              </Button>
            </div>
          </div>
          <Button size='sm' variant='outline' className='gap-1.5' disabled={exportReport.isPending} onClick={() => exportReport.mutate()}>
            <Download className='size-3.5' />
            {exportReport.isPending ? t('commercialAdmin.overview.exporting') : t('commercialAdmin.overview.export')}
          </Button>
        </CardContent>
      </Card>

      {ov && (
        <p className='text-muted-foreground text-xs'>
          {t('commercialAdmin.overview.rangeNote', { from: ov.from, to: ov.to, zone: ov.quota_timezone })}
        </p>
      )}

      <QueryBlock query={overview} count={kpis.length} empty={t('commercialAdmin.common.noData')}>
        <div className='grid grid-cols-2 gap-3 lg:grid-cols-4'>
          {kpis.map((k) => (
            <Card key={k.key} className='gap-2 py-4'>
              <CardHeader className='px-4'>
                <CardTitle className='text-muted-foreground font-mono text-[11px] font-medium uppercase'>
                  {t(`commercialAdmin.overview.kpi.${k.key}`)}
                </CardTitle>
              </CardHeader>
              <CardContent className='space-y-1 px-4'>
                <div className={`font-mono text-lg font-semibold break-words tabular-nums sm:text-xl ${k.tone ?? ''}`}>{k.value}</div>
                {k.sub && <p className='text-muted-foreground text-xs break-words'>{k.sub}</p>}
              </CardContent>
            </Card>
          ))}
        </div>
      </QueryBlock>
      <p className='text-muted-foreground text-xs'>{t('commercialAdmin.overview.profitNote')}</p>

      <Card>
        <CardHeader>
          <CardTitle className='text-base'>{t('commercialAdmin.overview.dailyTitle')}</CardTitle>
          <CardDescription>{t('commercialAdmin.overview.dailyDesc')}</CardDescription>
        </CardHeader>
        <CardContent className='h-72'>
          {chart.length === 0 ? (
            // While loading or after an error the KPI block above already says so.
            overview.isSuccess && <p className='text-muted-foreground py-24 text-center text-sm'>{t('commercialAdmin.common.noData')}</p>
          ) : (
            <ResponsiveContainer width='100%' height='100%'>
              <BarChart data={chart}>
                <CartesianGrid strokeDasharray='3 3' stroke='var(--border)' vertical={false} />
                <XAxis dataKey='date' tick={axisTick} stroke='var(--border)' />
                <YAxis tick={axisTick} stroke='var(--border)' width={48} />
                <Tooltip formatter={formatTooltipValue} contentStyle={tooltipStyle} cursor={{ fill: 'var(--muted)' }} />
                <Legend wrapperStyle={{ fontSize: 12 }} />
                <Bar dataKey='revenue' name={t('commercialAdmin.overview.kpi.revenue')} fill='var(--chart-2)' radius={[3, 3, 0, 0]} />
                <Bar dataKey='cost' name={t('commercialAdmin.overview.kpi.knownCost')} fill='var(--muted-foreground)' radius={[3, 3, 0, 0]} />
                <Bar dataKey='profit' name={t('commercialAdmin.overview.kpi.profit')} fill='var(--chart-3)' radius={[3, 3, 0, 0]} />
              </BarChart>
            </ResponsiveContainer>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className='text-base'>{t('commercialAdmin.overview.topModels')}</CardTitle>
          <CardDescription>{t('commercialAdmin.overview.topModelsDesc')}</CardDescription>
        </CardHeader>
        <CardContent>
          <div className='overflow-x-auto rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t('commercialAdmin.overview.model')}</TableHead>
                  <TableHead>{t('commercialAdmin.overview.requests')}</TableHead>
                  <TableHead>{t('commercialAdmin.overview.tokens')}</TableHead>
                  <TableHead>{t('commercialAdmin.overview.kpi.knownCost')}</TableHead>
                  <TableHead>{t('commercialAdmin.overview.walletRevenue')}</TableHead>
                  <TableHead>{t('commercialAdmin.overview.kpi.profit')}</TableHead>
                  <TableHead>{t('commercialAdmin.overview.kpi.unknownCost')}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                <QueryRows query={overview} colSpan={7} count={ov?.top_models.length ?? 0} empty={t('commercialAdmin.common.noData')}>
                  {ov?.top_models.map((m) => (
                    <TableRow key={m.model_id}>
                      <TableCell className='font-mono text-xs font-semibold'>{m.model_id || '-'}</TableCell>
                      <TableCell className='font-mono text-xs'>{m.requests.toLocaleString()}</TableCell>
                      <TableCell className='font-mono text-xs'>{m.total_tokens.toLocaleString()}</TableCell>
                      <TableCell className='font-mono text-xs'>{formatUSD(m.upstream_cost_micro, 4)}</TableCell>
                      <TableCell className='font-mono text-xs'>{formatUSD(m.wallet_revenue_micro, 4)}</TableCell>
                      <TableCell className={`font-mono text-xs font-semibold ${m.profit_micro < 0 ? 'text-destructive' : 'text-emerald-600 dark:text-emerald-400'}`}>
                        {formatUSD(m.profit_micro, 4)}
                      </TableCell>
                      <TableCell className='font-mono text-xs'>{m.unknown_cost_requests.toLocaleString()}</TableCell>
                    </TableRow>
                  ))}
                </QueryRows>
              </TableBody>
            </Table>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}
