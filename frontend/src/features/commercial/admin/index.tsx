// 职责: 实现管理员商业化运营后台：毛利对账看板、全站订单、用户钱包调账、套餐 CRUD、兑换码批量生成及白标品牌与支付配置 (/commercial)。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/routes/_authenticated/commercial/index.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json

import { useEffect, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Bar, BarChart, CartesianGrid, Legend, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import { Copy, Download, Plus, RefreshCw, Save, Search, ShieldAlert, Trash2, TrendingUp } from 'lucide-react';
import { toast } from 'sonner';
import { Header } from '@/components/layout/header';
import { Main } from '@/components/layout/main';
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Textarea } from '@/components/ui/textarea';
import { useAuthStore } from '@/stores/authStore';
import {
  commercialAdminApi,
  formatCNY,
  formatUSD,
  MICRO_USD_PER_USD,
  microToUSD,
  type CommercialPlan,
  type CommercialWallet,
  type RuntimeSettings,
} from '../api';
import { downloadSafeCsv } from '../csv';

const PAGE_SIZE = 20;

export default function CommercialAdminConsole() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const isOwner = Boolean(useAuthStore((s) => s.auth.user?.isOwner));

  const [overviewDays, setOverviewDays] = useState<number>(14);
  const [orderStatusFilter, setOrderStatusFilter] = useState('');
  const [ordersPage, setOrdersPage] = useState(0);
  const [walletSearch, setWalletSearch] = useState('');
  const [walletsPage, setWalletsPage] = useState(0);
  const [redeemPage, setRedeemPage] = useState(0);
  const [planToDelete, setPlanToDelete] = useState<CommercialPlan | null>(null);
  const [lastBatchCodes, setLastBatchCodes] = useState<string[]>([]);
  const [adjustTarget, setAdjustTarget] = useState<CommercialWallet | null>(null);
  const [adjustDelta, setAdjustDelta] = useState('10');
  const [adjustNote, setAdjustNote] = useState('');

  // New plan form state
  const [planForm, setPlanForm] = useState({
    slug: '',
    name_zh: '',
    name_en: '',
    desc_zh: '',
    desc_en: '',
    price_usd: '19.9',
    duration_days: '30',
    daily_quota_usd: '2',
    monthly_quota_usd: '35',
    allowed_models: '',
  });

  // Redeem batch form state
  const [redeemForm, setRedeemForm] = useState({
    count: '10',
    prefix: 'RDM-',
    value_usd: '5',
    max_uses: '1',
    expires_in_days: '90',
    batch_label: 'promo',
  });

  // Runtime settings draft state + raw string numeric inputs so editing decimals never snaps prematurely.
  const [settingsDraft, setSettingsDraft] = useState<RuntimeSettings | null>(null);
  const [numInputs, setNumInputs] = useState({
    sell_price_multiplier: '1.2',
    cny_per_usd: '7.2',
    welcome_credit_usd: '1',
    min_reserve_usd: '0.01',
    fallback_per_1k_usd: '0.001',
    invite_rebate_percent: '10',
    invite_rebate_fixed_usd: '0',
  });

  const overviewQuery = useQuery({
    queryKey: ['commercial-admin', 'overview', overviewDays],
    queryFn: () => commercialAdminApi.getOverview(overviewDays),
    enabled: isOwner,
  });
  const ordersQuery = useQuery({
    queryKey: ['commercial-admin', 'orders', orderStatusFilter, ordersPage],
    queryFn: () => commercialAdminApi.listOrders(orderStatusFilter, PAGE_SIZE, ordersPage * PAGE_SIZE),
    enabled: isOwner,
  });
  const walletsQuery = useQuery({
    queryKey: ['commercial-admin', 'wallets', walletSearch, walletsPage],
    queryFn: () => commercialAdminApi.listWallets(PAGE_SIZE, walletsPage * PAGE_SIZE, walletSearch),
    enabled: isOwner,
  });
  const plansQuery = useQuery({
    queryKey: ['commercial-admin', 'plans'],
    queryFn: () => commercialAdminApi.listPlans(),
    enabled: isOwner,
  });
  const redeemQuery = useQuery({
    queryKey: ['commercial-admin', 'redeem-codes', redeemPage],
    queryFn: () => commercialAdminApi.listRedeemCodes(PAGE_SIZE, redeemPage * PAGE_SIZE),
    enabled: isOwner,
  });
  const settingsQuery = useQuery({
    queryKey: ['commercial-admin', 'settings'],
    queryFn: () => commercialAdminApi.getSettings(),
    enabled: isOwner,
  });

  useEffect(() => {
    if (settingsQuery.data) {
      const d = settingsQuery.data;
      setSettingsDraft(d);
      setNumInputs({
        sell_price_multiplier: String(d.sell_price_multiplier),
        cny_per_usd: String(d.cny_per_usd),
        welcome_credit_usd: String(microToUSD(d.welcome_credit_micro_usd)),
        min_reserve_usd: String(microToUSD(d.min_reserve_micro_usd)),
        fallback_per_1k_usd: String(microToUSD(d.fallback_per_1k_micro_usd)),
        invite_rebate_percent: String(d.invite_rebate_percent),
        invite_rebate_fixed_usd: String(microToUSD(d.invite_rebate_fixed_micro_usd)),
      });
    }
  }, [settingsQuery.data]);

  const refreshAll = () => {
    void queryClient.invalidateQueries({ queryKey: ['commercial-admin'] });
    void queryClient.invalidateQueries({ queryKey: ['commercial'] });
  };

  const adjustMutation = useMutation({
    mutationFn: () => {
      if (!adjustTarget) throw new Error('No target user');
      return commercialAdminApi.adjustWallet(adjustTarget.user_id, parseFloat(adjustDelta), adjustNote);
    },
    onSuccess: () => {
      toast.success(t('commercial.admin.wallets.adjustSuccess'));
      setAdjustTarget(null);
      setAdjustNote('');
      refreshAll();
    },
    onError: (e: Error) => toast.error(e.message),
  });

  const createPlanMutation = useMutation({
    mutationFn: () =>
      commercialAdminApi.createPlan({
        slug: planForm.slug.trim(),
        name_zh: planForm.name_zh.trim(),
        name_en: planForm.name_en.trim(),
        desc_zh: planForm.desc_zh.trim(),
        desc_en: planForm.desc_en.trim(),
        price_micro: Math.round(parseFloat(planForm.price_usd) * MICRO_USD_PER_USD),
        duration_days: parseInt(planForm.duration_days, 10) || 30,
        daily_quota_micro: Math.round((parseFloat(planForm.daily_quota_usd) || 0) * MICRO_USD_PER_USD),
        monthly_quota_micro: Math.round((parseFloat(planForm.monthly_quota_usd) || 0) * MICRO_USD_PER_USD),
        allowed_models: planForm.allowed_models
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean),
        enabled: true,
      }),
    onSuccess: () => {
      toast.success(t('commercial.admin.plans.created'));
      setPlanForm({
        slug: '',
        name_zh: '',
        name_en: '',
        desc_zh: '',
        desc_en: '',
        price_usd: '19.9',
        duration_days: '30',
        daily_quota_usd: '2',
        monthly_quota_usd: '35',
        allowed_models: '',
      });
      refreshAll();
    },
    onError: (e: Error) => toast.error(e.message),
  });

  const deletePlanMutation = useMutation({
    mutationFn: (id: number) => commercialAdminApi.deletePlan(id),
    onSuccess: () => {
      toast.success(t('commercial.admin.plans.deleted'));
      refreshAll();
    },
    onError: (e: Error) => toast.error(e.message),
  });

  const togglePlanMutation = useMutation({
    mutationFn: (plan: CommercialPlan) => commercialAdminApi.updatePlan(plan.id, { ...plan, enabled: !plan.enabled }),
    onSuccess: () => {
      toast.success(t('commercial.admin.plans.updated'));
      refreshAll();
    },
    onError: (e: Error) => toast.error(e.message),
  });

  const batchRedeemMutation = useMutation({
    mutationFn: () =>
      commercialAdminApi.batchCreateRedeemCodes({
        count: parseInt(redeemForm.count, 10) || 1,
        prefix: redeemForm.prefix.trim() || 'RDM-',
        value_usd: parseFloat(redeemForm.value_usd) || 1,
        max_uses: parseInt(redeemForm.max_uses, 10) || 1,
        expires_in_days: parseInt(redeemForm.expires_in_days, 10) || 0,
        batch_label: redeemForm.batch_label.trim(),
      }),
    onSuccess: (res) => {
      setLastBatchCodes(res.items.map((item) => item.code));
      toast.success(t('commercial.admin.redeem.generated', { count: res.items.length }));
      refreshAll();
    },
    onError: (e: Error) => toast.error(e.message),
  });

  const deleteRedeemMutation = useMutation({
    mutationFn: (id: number) => commercialAdminApi.deleteRedeemCode(id),
    onSuccess: () => refreshAll(),
    onError: (e: Error) => toast.error(e.message),
  });

  const saveSettingsMutation = useMutation({
    mutationFn: () => {
      if (!settingsDraft) throw new Error('Settings not loaded');
      const parseSafe = (v: string, fallback: number) => {
        const n = Number.parseFloat(v);
        return Number.isFinite(n) ? n : fallback;
      };
      const payload: RuntimeSettings = {
        ...settingsDraft,
        sell_price_multiplier: Math.max(0.01, parseSafe(numInputs.sell_price_multiplier, settingsDraft.sell_price_multiplier)),
        cny_per_usd: Math.max(0.01, parseSafe(numInputs.cny_per_usd, settingsDraft.cny_per_usd)),
        welcome_credit_micro_usd: Math.max(0, Math.round(parseSafe(numInputs.welcome_credit_usd, 0) * MICRO_USD_PER_USD)),
        min_reserve_micro_usd: Math.max(0, Math.round(parseSafe(numInputs.min_reserve_usd, 0.01) * MICRO_USD_PER_USD)),
        fallback_per_1k_micro_usd: Math.max(0, Math.round(parseSafe(numInputs.fallback_per_1k_usd, 0) * MICRO_USD_PER_USD)),
        invite_rebate_percent: Math.min(50, Math.max(0, parseSafe(numInputs.invite_rebate_percent, 0))),
        invite_rebate_fixed_micro_usd: Math.max(0, Math.round(parseSafe(numInputs.invite_rebate_fixed_usd, 0) * MICRO_USD_PER_USD)),
      };
      return commercialAdminApi.updateSettings(payload);
    },
    onSuccess: (saved) => {
      setSettingsDraft(saved);
      setNumInputs({
        sell_price_multiplier: String(saved.sell_price_multiplier),
        cny_per_usd: String(saved.cny_per_usd),
        welcome_credit_usd: String(microToUSD(saved.welcome_credit_micro_usd)),
        min_reserve_usd: String(microToUSD(saved.min_reserve_micro_usd)),
        fallback_per_1k_usd: String(microToUSD(saved.fallback_per_1k_micro_usd)),
        invite_rebate_percent: String(saved.invite_rebate_percent),
        invite_rebate_fixed_usd: String(microToUSD(saved.invite_rebate_fixed_micro_usd)),
      });
      toast.success(t('commercial.admin.settings.saved'));
      refreshAll();
    },
    onError: (e: Error) => toast.error(e.message),
  });

  const wallets = walletsQuery.data?.items ?? [];
  const walletsTotal = walletsQuery.data?.total ?? 0;
  const ordersTotal = ordersQuery.data?.total ?? 0;
  const redeemTotal = redeemQuery.data?.total ?? 0;

  if (!isOwner) {
    return (
      <>
        <Header fixed />
        <Main>
          <Card className='mx-auto mt-12 max-w-lg text-center'>
            <CardHeader>
              <div className='bg-destructive/10 text-destructive mx-auto mb-2 flex size-12 items-center justify-center rounded-full'>
                <ShieldAlert className='size-6' />
              </div>
              <CardTitle>{t('commercial.admin.forbiddenTitle')}</CardTitle>
              <CardDescription>{t('commercial.admin.forbiddenDesc')}</CardDescription>
            </CardHeader>
            <CardContent>
              <Link to='/billing'>
                <Button>{t('commercial.admin.backToBilling')}</Button>
              </Link>
            </CardContent>
          </Card>
        </Main>
      </>
    );
  }

  const ov = overviewQuery.data;
  const chartData = (ov?.daily_series ?? []).map((pt) => ({
    date: pt.date.slice(5),
    retail: Number(microToUSD(pt.retail_charge_micro).toFixed(4)),
    upstream: Number(microToUSD(pt.upstream_cost_micro).toFixed(4)),
    profit: Number(microToUSD(pt.profit_micro).toFixed(4)),
  }));

  return (
    <>
      <Header fixed />
      <Main>
        <div className='mb-6 flex flex-wrap items-center justify-between gap-3'>
          <div>
            <h1 className='text-2xl font-bold tracking-tight'>{t('commercial.admin.title')}</h1>
            <p className='text-muted-foreground text-sm'>{t('commercial.admin.subtitle')}</p>
          </div>
          <Button variant='outline' size='sm' className='gap-1.5' onClick={refreshAll}>
            <RefreshCw className='size-3.5' />
            {t('common.buttons.refresh', { defaultValue: 'Refresh' })}
          </Button>
        </div>

        <Tabs defaultValue='overview' className='space-y-6'>
          <TabsList className='flex-wrap'>
            <TabsTrigger value='overview'>{t('commercial.admin.tabs.overview')}</TabsTrigger>
            <TabsTrigger value='orders'>{t('commercial.admin.tabs.orders')}</TabsTrigger>
            <TabsTrigger value='wallets'>{t('commercial.admin.tabs.wallets')}</TabsTrigger>
            <TabsTrigger value='plans'>{t('commercial.admin.tabs.plans')}</TabsTrigger>
            <TabsTrigger value='redeem'>{t('commercial.admin.tabs.redeem')}</TabsTrigger>
            <TabsTrigger value='settings'>{t('commercial.admin.tabs.settings')}</TabsTrigger>
          </TabsList>

          {/* TAB 1: Profit Reconciliation & KPIs */}
          <TabsContent value='overview' className='space-y-6'>
            <div className='flex flex-wrap items-center justify-end gap-1.5'>
              {[7, 14, 30, 90].map((d) => (
                <Button
                  key={d}
                  size='sm'
                  variant={overviewDays === d ? 'default' : 'outline'}
                  className='h-7 font-mono text-xs'
                  onClick={() => setOverviewDays(d)}
                >
                  {t('commercial.admin.rangeDays', { days: d })}
                </Button>
              ))}
            </div>

            <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
              {[
                { label: t('commercial.admin.kpi.totalTopup'), value: formatUSD(ov?.total_topup_micro, 2) },
                { label: t('commercial.admin.kpi.retailRevenue'), value: formatUSD(ov?.total_retail_charge_micro, 4) },
                { label: t('commercial.admin.kpi.upstreamCost'), value: formatUSD(ov?.total_upstream_cost_micro, 4) },
                {
                  label: t('commercial.admin.kpi.grossProfit'),
                  value: `${formatUSD(ov?.gross_profit_micro, 4)} (${(ov?.gross_margin_percent ?? 0).toFixed(1)}%)`,
                  highlight: true,
                },
                { label: t('commercial.admin.kpi.walletLiability'), value: formatUSD(ov?.total_wallet_balance_micro, 2) },
                { label: t('commercial.admin.kpi.totalUsers'), value: String(ov?.total_users ?? 0) },
                { label: t('commercial.admin.kpi.activeSubs'), value: String(ov?.active_subscriptions ?? 0) },
                { label: t('commercial.admin.kpi.totalRebates'), value: formatUSD(ov?.total_rebates_micro, 2) },
              ].map((kpi) => (
                <Card key={kpi.label}>
                  <CardHeader className='pb-2'>
                    <CardTitle className='text-muted-foreground font-mono text-[11px] font-medium uppercase'>{kpi.label}</CardTitle>
                  </CardHeader>
                  <CardContent>
                    <div className={`font-mono text-xl font-semibold tabular-nums ${kpi.highlight ? 'text-emerald-600 dark:text-emerald-400' : ''}`}>
                      {kpi.value}
                    </div>
                  </CardContent>
                </Card>
              ))}
            </div>

            <Card>
              <CardHeader>
                <CardTitle className='flex items-center gap-2 text-base'>
                  <TrendingUp className='size-4' />
                  {t('commercial.admin.charts.dailyProfitTitle')}
                </CardTitle>
              </CardHeader>
              <CardContent className='h-72'>
                <ResponsiveContainer width='100%' height='100%'>
                  <BarChart data={chartData}>
                    <CartesianGrid strokeDasharray='3 3' className='stroke-border' />
                    <XAxis dataKey='date' tick={{ fontSize: 11 }} />
                    <YAxis tick={{ fontSize: 11 }} />
                    <Tooltip />
                    <Legend />
                    <Bar dataKey='retail' name={t('commercial.admin.charts.retail')} fill='#0070f3' radius={[3, 3, 0, 0]} />
                    <Bar dataKey='upstream' name={t('commercial.admin.charts.upstream')} fill='#a1a1aa' radius={[3, 3, 0, 0]} />
                    <Bar dataKey='profit' name={t('commercial.admin.charts.profit')} fill='#10b981' radius={[3, 3, 0, 0]} />
                  </BarChart>
                </ResponsiveContainer>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className='text-base'>{t('commercial.admin.charts.topModelsTitle')}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className='overflow-x-auto rounded-md border'>
                  <table className='w-full text-left text-sm'>
                    <thead className='bg-muted/50 border-b text-xs'>
                      <tr>
                        <th className='px-3 py-2.5'>{t('commercial.portal.pricing.model')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.charts.requests')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.charts.tokens')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.charts.upstream')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.charts.retail')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.charts.profit')}</th>
                      </tr>
                    </thead>
                    <tbody className='divide-y'>
                      {(ov?.top_models ?? []).length === 0 ? (
                        <tr>
                          <td colSpan={6} className='text-muted-foreground px-3 py-8 text-center'>
                            {t('commercial.admin.charts.noData')}
                          </td>
                        </tr>
                      ) : (
                        (ov?.top_models ?? []).map((m) => (
                          <tr key={m.model_id}>
                            <td className='px-3 py-2.5 font-mono text-xs font-semibold'>{m.model_id}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{m.requests}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{m.total_tokens.toLocaleString()}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(m.upstream_cost_micro, 4)}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(m.retail_charge_micro, 4)}</td>
                            <td className='px-3 py-2.5 font-mono text-xs font-semibold text-emerald-600 dark:text-emerald-400'>
                              {formatUSD(m.profit_micro, 4)}
                            </td>
                          </tr>
                        ))
                      )}
                    </tbody>
                  </table>
                </div>
              </CardContent>
            </Card>
          </TabsContent>

          {/* TAB 2: Platform Orders */}
          <TabsContent value='orders'>
            <Card>
              <CardHeader className='flex flex-wrap flex-row items-center justify-between gap-2'>
                <CardTitle>{t('commercial.admin.tabs.orders')}</CardTitle>
                <div className='flex flex-wrap items-center gap-1.5'>
                  {['', 'pending', 'paid', 'failed'].map((st) => (
                    <Button
                      key={st || 'all'}
                      size='sm'
                      variant={orderStatusFilter === st ? 'default' : 'outline'}
                      onClick={() => {
                        setOrderStatusFilter(st);
                        setOrdersPage(0);
                      }}
                    >
                      {st ? t(`commercial.billing.orders.statuses.${st}`, { defaultValue: st }) : t('commercial.billing.ledger.allTypes')}
                    </Button>
                  ))}
                  <Button
                    size='sm'
                    variant='outline'
                    className='gap-1.5'
                    onClick={() => {
                      const items = ordersQuery.data?.items ?? [];
                      downloadSafeCsv(
                        `ai-routers-orders-${new Date().toISOString().slice(0, 10)}.csv`,
                        ['OrderNo', 'User', 'Provider', 'Channel', 'CreditUSD', 'Currency', 'PayableCNYCents', 'Status', 'CreatedAt'],
                        items.map((o) => [
                          o.order_no,
                          o.user_email || `#${o.user_id}`,
                          o.provider,
                          o.pay_channel,
                          microToUSD(o.amount_micro).toFixed(2),
                          o.currency,
                          o.pay_amount_cny_cents,
                          o.status,
                          o.created_at,
                        ])
                      );
                    }}
                  >
                    <Download className='size-3.5' />
                    {t('commercial.admin.orders.exportCsv')}
                  </Button>
                </div>
              </CardHeader>
              <CardContent>
                <div className='overflow-x-auto rounded-md border'>
                  <table className='w-full text-left text-sm'>
                    <thead className='bg-muted/50 border-b text-xs'>
                      <tr>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.orderNo')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.wallets.user')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.provider')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.amount')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.payable')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.status')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.createdAt')}</th>
                      </tr>
                    </thead>
                    <tbody className='divide-y'>
                      {(ordersQuery.data?.items ?? []).length === 0 ? (
                        <tr>
                          <td colSpan={7} className='text-muted-foreground px-3 py-8 text-center'>
                            {t('commercial.billing.orders.empty')}
                          </td>
                        </tr>
                      ) : (
                        (ordersQuery.data?.items ?? []).map((o) => (
                          <tr key={o.id}>
                            <td className='px-3 py-2.5 font-mono text-xs'>{o.order_no}</td>
                            <td className='px-3 py-2.5 text-xs'>{o.user_email || `#${o.user_id}`}</td>
                            <td className='px-3 py-2.5 text-xs uppercase'>{o.provider} / {o.pay_channel}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(o.amount_micro, 2)}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>
                              {o.currency === 'USD' ? formatUSD(o.amount_micro, 2) : formatCNY(o.pay_amount_cny_cents)}
                            </td>
                            <td className='px-3 py-2.5'>
                              <Badge variant={o.status === 'paid' ? 'default' : 'secondary'}>
                                {t(`commercial.billing.orders.statuses.${o.status}`, { defaultValue: o.status })}
                              </Badge>
                            </td>
                            <td className='text-muted-foreground px-3 py-2.5 font-mono text-xs'>
                              {new Date(o.created_at).toLocaleString()}
                            </td>
                          </tr>
                        ))
                      )}
                    </tbody>
                  </table>
                </div>
                {ordersTotal > PAGE_SIZE && (
                  <div className='mt-3 flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-mono tabular-nums'>
                      {t('commercial.admin.pagination.showing', {
                        from: ordersPage * PAGE_SIZE + 1,
                        to: Math.min((ordersPage + 1) * PAGE_SIZE, ordersTotal),
                        total: ordersTotal,
                      })}
                    </span>
                    <div className='flex gap-2'>
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={ordersPage === 0}
                        onClick={() => setOrdersPage((p) => Math.max(0, p - 1))}
                      >
                        {t('commercial.admin.pagination.prev')}
                      </Button>
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={(ordersPage + 1) * PAGE_SIZE >= ordersTotal}
                        onClick={() => setOrdersPage((p) => p + 1)}
                      >
                        {t('commercial.admin.pagination.next')}
                      </Button>
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
          </TabsContent>

          {/* TAB 3: User Wallets */}
          <TabsContent value='wallets'>
            <Card>
              <CardHeader className='flex flex-col justify-between gap-3 sm:flex-row sm:items-center'>
                <CardTitle>{t('commercial.admin.tabs.wallets')}</CardTitle>
                <div className='flex flex-wrap items-center gap-2'>
                  <div className='relative w-64'>
                    <Search className='text-muted-foreground absolute top-2.5 left-2.5 size-4' />
                    <Input
                      value={walletSearch}
                      onChange={(e) => {
                        setWalletSearch(e.target.value);
                        setWalletsPage(0);
                      }}
                      placeholder={t('commercial.admin.wallets.searchPlaceholder')}
                      className='h-9 pl-8 text-xs'
                    />
                  </div>
                  <Button
                    size='sm'
                    variant='outline'
                    className='h-9 gap-1.5'
                    onClick={() =>
                      downloadSafeCsv(
                        `ai-routers-wallets-${new Date().toISOString().slice(0, 10)}.csv`,
                        ['UserID', 'Email', 'BalanceUSD', 'InflightUSD', 'RechargedUSD', 'ConsumedUSD', 'InviteCode'],
                        wallets.map((w) => [
                          w.user_id,
                          w.user_email || '',
                          microToUSD(w.balance_micro).toFixed(4),
                          microToUSD(w.inflight_micro).toFixed(4),
                          microToUSD(w.total_recharged_micro).toFixed(2),
                          microToUSD(w.total_consumed_micro).toFixed(4),
                          w.invite_code,
                        ])
                      )
                    }
                  >
                    <Download className='size-3.5' />
                    {t('commercial.admin.wallets.exportCsv')}
                  </Button>
                </div>
              </CardHeader>
              <CardContent>
                <div className='overflow-x-auto rounded-md border'>
                  <table className='w-full text-left text-sm'>
                    <thead className='bg-muted/50 border-b font-mono text-[11px] uppercase'>
                      <tr>
                        <th className='px-3 py-2.5'>{t('commercial.admin.wallets.user')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.wallets.balance')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.wallets.inflight')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.wallets.recharged')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.wallets.consumed')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.wallets.inviteCode')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.action')}</th>
                      </tr>
                    </thead>
                    <tbody className='divide-y'>
                      {wallets.map((w) => (
                        <tr key={w.user_id}>
                          <td className='px-3 py-2.5 text-xs'>
                            <div className='font-medium'>{w.user_email || `User #${w.user_id}`}</div>
                            <div className='text-muted-foreground'>ID: {w.user_id}</div>
                          </td>
                          <td className='px-3 py-2.5 font-mono text-xs font-semibold'>{formatUSD(w.balance_micro, 4)}</td>
                          <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(w.inflight_micro, 4)}</td>
                          <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(w.total_recharged_micro, 2)}</td>
                          <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(w.total_consumed_micro, 4)}</td>
                          <td className='px-3 py-2.5 font-mono text-xs'>{w.invite_code}</td>
                          <td className='px-3 py-2.5'>
                            <Button size='sm' variant='outline' onClick={() => setAdjustTarget(w)}>
                              {t('commercial.admin.wallets.adjust')}
                            </Button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {walletsTotal > PAGE_SIZE && (
                  <div className='mt-3 flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-mono tabular-nums'>
                      {t('commercial.admin.pagination.showing', {
                        from: walletsPage * PAGE_SIZE + 1,
                        to: Math.min((walletsPage + 1) * PAGE_SIZE, walletsTotal),
                        total: walletsTotal,
                      })}
                    </span>
                    <div className='flex gap-2'>
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={walletsPage === 0}
                        onClick={() => setWalletsPage((p) => Math.max(0, p - 1))}
                      >
                        {t('commercial.admin.pagination.prev')}
                      </Button>
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={(walletsPage + 1) * PAGE_SIZE >= walletsTotal}
                        onClick={() => setWalletsPage((p) => p + 1)}
                      >
                        {t('commercial.admin.pagination.next')}
                      </Button>
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
          </TabsContent>

          {/* TAB 4: Plan Manager */}
          <TabsContent value='plans' className='space-y-6'>
            <Card>
              <CardHeader>
                <CardTitle>{t('commercial.admin.plans.createTitle')}</CardTitle>
              </CardHeader>
              <CardContent className='grid gap-4 sm:grid-cols-2 lg:grid-cols-3'>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.slug')}</Label>
                  <Input value={planForm.slug} onChange={(e) => setPlanForm({ ...planForm, slug: e.target.value })} placeholder='coding-max' />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.nameZh')}</Label>
                  <Input value={planForm.name_zh} onChange={(e) => setPlanForm({ ...planForm, name_zh: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.nameEn')}</Label>
                  <Input value={planForm.name_en} onChange={(e) => setPlanForm({ ...planForm, name_en: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.priceUsd')}</Label>
                  <Input type='number' value={planForm.price_usd} onChange={(e) => setPlanForm({ ...planForm, price_usd: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.durationDays')}</Label>
                  <Input type='number' value={planForm.duration_days} onChange={(e) => setPlanForm({ ...planForm, duration_days: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.dailyQuotaUsd')}</Label>
                  <Input type='number' value={planForm.daily_quota_usd} onChange={(e) => setPlanForm({ ...planForm, daily_quota_usd: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.monthlyQuotaUsd')}</Label>
                  <Input type='number' value={planForm.monthly_quota_usd} onChange={(e) => setPlanForm({ ...planForm, monthly_quota_usd: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.descZh')}</Label>
                  <Input value={planForm.desc_zh} onChange={(e) => setPlanForm({ ...planForm, desc_zh: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.plans.descEn')}</Label>
                  <Input value={planForm.desc_en} onChange={(e) => setPlanForm({ ...planForm, desc_en: e.target.value })} />
                </div>
                <div className='space-y-1.5 sm:col-span-2 lg:col-span-3'>
                  <Label>{t('commercial.admin.plans.allowedModels')}</Label>
                  <Input
                    value={planForm.allowed_models}
                    placeholder={t('commercial.admin.plans.allowedModelsPlaceholder')}
                    onChange={(e) => setPlanForm({ ...planForm, allowed_models: e.target.value })}
                  />
                </div>
                <div className='sm:col-span-2 lg:col-span-3'>
                  <Button
                    className='gap-1.5'
                    disabled={!planForm.slug.trim() || createPlanMutation.isPending}
                    onClick={() => createPlanMutation.mutate()}
                  >
                    <Plus className='size-4' />
                    {t('commercial.admin.plans.createBtn')}
                  </Button>
                </div>
              </CardContent>
            </Card>

            <div className='grid gap-4 md:grid-cols-3'>
              {(plansQuery.data?.items ?? []).map((p) => (
                <Card key={p.id}>
                  <CardHeader>
                    <div className='flex items-start justify-between gap-2'>
                      <div>
                        <CardTitle className='text-base'>{p.name_zh} / {p.name_en}</CardTitle>
                        <CardDescription className='font-mono text-xs'>{p.slug}</CardDescription>
                      </div>
                      <Button size='icon' variant='ghost' onClick={() => setPlanToDelete(p)}>
                        <Trash2 className='text-destructive size-4' />
                      </Button>
                    </div>
                  </CardHeader>
                  <CardContent className='space-y-2 text-xs'>
                    <div>
                      {t('commercial.admin.plans.priceLabel')}:{' '}
                      <strong className='font-mono tabular-nums'>{formatUSD(p.price_micro, 2)}</strong> / {p.duration_days}d
                    </div>
                    <div className='font-mono tabular-nums'>
                      {t('commercial.admin.plans.dailyQuota')}: {formatUSD(p.daily_quota_micro, 2)} ·{' '}
                      {t('commercial.admin.plans.monthlyQuota')}: {formatUSD(p.monthly_quota_micro, 2)}
                    </div>
                    {p.allowed_models && p.allowed_models.length > 0 && (
                      <div className='text-muted-foreground font-mono text-[11px]'>
                        {t('commercial.admin.plans.modelsLabel')}: {p.allowed_models.join(', ')}
                      </div>
                    )}
                    <div className='border-border flex items-center justify-between border-t pt-2.5'>
                      <span className='text-muted-foreground'>
                        {t('commercial.admin.plans.toggleEnabled')}:{' '}
                        <strong className='text-foreground'>
                          {p.enabled ? t('commercial.admin.plans.enabled') : t('commercial.admin.plans.disabled')}
                        </strong>
                      </span>
                      <Switch
                        checked={p.enabled}
                        disabled={togglePlanMutation.isPending}
                        onCheckedChange={() => togglePlanMutation.mutate(p)}
                      />
                    </div>
                  </CardContent>
                </Card>
              ))}
            </div>
          </TabsContent>

          {/* TAB 5: Redeem Code Batch Manager */}
          <TabsContent value='redeem' className='space-y-6'>
            <Card>
              <CardHeader>
                <CardTitle>{t('commercial.admin.redeem.generateTitle')}</CardTitle>
              </CardHeader>
              <CardContent className='grid gap-4 sm:grid-cols-3 lg:grid-cols-6'>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.redeem.count')}</Label>
                  <Input type='number' value={redeemForm.count} onChange={(e) => setRedeemForm({ ...redeemForm, count: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.redeem.prefix')}</Label>
                  <Input value={redeemForm.prefix} onChange={(e) => setRedeemForm({ ...redeemForm, prefix: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.redeem.valueUsd')}</Label>
                  <Input type='number' value={redeemForm.value_usd} onChange={(e) => setRedeemForm({ ...redeemForm, value_usd: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.redeem.maxUses')}</Label>
                  <Input type='number' value={redeemForm.max_uses} onChange={(e) => setRedeemForm({ ...redeemForm, max_uses: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.redeem.expiresDays')}</Label>
                  <Input type='number' value={redeemForm.expires_in_days} onChange={(e) => setRedeemForm({ ...redeemForm, expires_in_days: e.target.value })} />
                </div>
                <div className='space-y-1.5'>
                  <Label>{t('commercial.admin.redeem.batchLabel')}</Label>
                  <Input value={redeemForm.batch_label} onChange={(e) => setRedeemForm({ ...redeemForm, batch_label: e.target.value })} />
                </div>
                <div className='flex flex-wrap items-center gap-2 sm:col-span-3 lg:col-span-6'>
                  <Button disabled={batchRedeemMutation.isPending} onClick={() => batchRedeemMutation.mutate()}>
                    {t('commercial.admin.redeem.generateBtn')}
                  </Button>
                  {lastBatchCodes.length > 0 && (
                    <Button
                      variant='outline'
                      className='gap-1.5'
                      onClick={() => {
                        void navigator.clipboard.writeText(lastBatchCodes.join('\n'));
                        toast.success(t('commercial.admin.redeem.batchCopied', { count: lastBatchCodes.length }));
                      }}
                    >
                      <Copy className='size-3.5' />
                      {t('commercial.admin.redeem.copyBatch', { count: lastBatchCodes.length })}
                    </Button>
                  )}
                </div>
              </CardContent>
            </Card>

            <Card>
              <CardContent className='pt-6'>
                <div className='overflow-x-auto rounded-md border'>
                  <table className='w-full text-left text-sm'>
                    <thead className='bg-muted/50 border-b text-xs'>
                      <tr>
                        <th className='px-3 py-2.5'>{t('commercial.admin.redeem.code')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.redeem.value')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.redeem.usage')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.redeem.expires')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.admin.redeem.batchLabel')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.action')}</th>
                      </tr>
                    </thead>
                    <tbody className='divide-y'>
                      {(redeemQuery.data?.items ?? []).map((rc) => (
                        <tr key={rc.id}>
                          <td className='px-3 py-2.5 font-mono text-xs font-semibold'>{rc.code}</td>
                          <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(rc.value_micro, 2)}</td>
                          <td className='px-3 py-2.5 font-mono text-xs'>{rc.used_count} / {rc.max_uses}</td>
                          <td className='text-muted-foreground px-3 py-2.5 font-mono text-xs'>
                            {rc.expires_at ? new Date(rc.expires_at).toLocaleDateString() : t('commercial.admin.redeem.never')}
                          </td>
                          <td className='px-3 py-2.5 text-xs'>{rc.batch_label || '-'}</td>
                          <td className='flex gap-1 px-3 py-2.5'>
                            <Button
                              size='icon'
                              variant='ghost'
                              onClick={() => {
                                void navigator.clipboard.writeText(rc.code);
                                toast.success(t('commercial.portal.docs.copied'));
                              }}
                            >
                              <Copy className='size-3.5' />
                            </Button>
                            <Button size='icon' variant='ghost' onClick={() => deleteRedeemMutation.mutate(rc.id)}>
                              <Trash2 className='text-destructive size-3.5' />
                            </Button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {redeemTotal > PAGE_SIZE && (
                  <div className='mt-3 flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-mono tabular-nums'>
                      {t('commercial.admin.pagination.showing', {
                        from: redeemPage * PAGE_SIZE + 1,
                        to: Math.min((redeemPage + 1) * PAGE_SIZE, redeemTotal),
                        total: redeemTotal,
                      })}
                    </span>
                    <div className='flex gap-2'>
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={redeemPage === 0}
                        onClick={() => setRedeemPage((p) => Math.max(0, p - 1))}
                      >
                        {t('commercial.admin.pagination.prev')}
                      </Button>
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={(redeemPage + 1) * PAGE_SIZE >= redeemTotal}
                        onClick={() => setRedeemPage((p) => p + 1)}
                      >
                        {t('commercial.admin.pagination.next')}
                      </Button>
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
          </TabsContent>

          {/* TAB 6: White-Label Brand, Billing Rules & Payment Gateways */}
          <TabsContent value='settings' className='space-y-6'>
            {settingsDraft && (
              <>
                <Card>
                  <CardHeader>
                    <CardTitle>{t('commercial.admin.settings.brandSection')}</CardTitle>
                  </CardHeader>
                  <CardContent className='grid gap-4 sm:grid-cols-2'>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.brandName')}</Label>
                      <Input value={settingsDraft.brand_name} onChange={(e) => setSettingsDraft({ ...settingsDraft, brand_name: e.target.value })} />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.brandNameZh')}</Label>
                      <Input value={settingsDraft.brand_name_zh} onChange={(e) => setSettingsDraft({ ...settingsDraft, brand_name_zh: e.target.value })} />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.tagline')}</Label>
                      <Input value={settingsDraft.brand_tagline} onChange={(e) => setSettingsDraft({ ...settingsDraft, brand_tagline: e.target.value })} />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.taglineZh')}</Label>
                      <Input value={settingsDraft.brand_tagline_zh} onChange={(e) => setSettingsDraft({ ...settingsDraft, brand_tagline_zh: e.target.value })} />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.description')}</Label>
                      <Textarea value={settingsDraft.brand_description} onChange={(e) => setSettingsDraft({ ...settingsDraft, brand_description: e.target.value })} />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.descriptionZh')}</Label>
                      <Textarea value={settingsDraft.brand_description_zh} onChange={(e) => setSettingsDraft({ ...settingsDraft, brand_description_zh: e.target.value })} />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.logoUrl')}</Label>
                      <Input value={settingsDraft.brand_logo_url} onChange={(e) => setSettingsDraft({ ...settingsDraft, brand_logo_url: e.target.value })} />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.supportEmail')}</Label>
                      <Input value={settingsDraft.support_email} onChange={(e) => setSettingsDraft({ ...settingsDraft, support_email: e.target.value })} />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.publicApiBase')}</Label>
                      <Input value={settingsDraft.public_api_base_url} onChange={(e) => setSettingsDraft({ ...settingsDraft, public_api_base_url: e.target.value })} placeholder='https://api.yourdomain.com' />
                    </div>
                    <div className='space-y-1.5'>
                      <Label>{t('commercial.admin.settings.publicWebBase')}</Label>
                      <Input value={settingsDraft.public_web_base_url} onChange={(e) => setSettingsDraft({ ...settingsDraft, public_web_base_url: e.target.value })} placeholder='https://yourdomain.com' />
                    </div>
                  </CardContent>
                </Card>

                <Card>
                  <CardHeader>
                    <CardTitle>{t('commercial.admin.settings.billingSection')}</CardTitle>
                  </CardHeader>
                  <CardContent className='space-y-5'>
                    <div className='grid gap-4 sm:grid-cols-3'>
                      <div className='flex items-center justify-between rounded-md border p-3'>
                        <Label>{t('commercial.admin.settings.allowSelfRegister')}</Label>
                        <Switch
                          checked={settingsDraft.allow_self_registration}
                          onCheckedChange={(v) => setSettingsDraft({ ...settingsDraft, allow_self_registration: v })}
                        />
                      </div>
                      <div className='flex items-center justify-between rounded-md border p-3'>
                        <Label>{t('commercial.admin.settings.enforceBilling')}</Label>
                        <Switch
                          checked={settingsDraft.enforce_billing}
                          onCheckedChange={(v) => setSettingsDraft({ ...settingsDraft, enforce_billing: v })}
                        />
                      </div>
                      <div className='flex items-center justify-between rounded-md border p-3'>
                        <Label>{t('commercial.admin.settings.enforceForOwners')}</Label>
                        <Switch
                          checked={settingsDraft.enforce_for_owners}
                          onCheckedChange={(v) => setSettingsDraft({ ...settingsDraft, enforce_for_owners: v })}
                        />
                      </div>
                    </div>

                    <div className='grid gap-4 sm:grid-cols-2 lg:grid-cols-5'>
                      <div className='space-y-1.5'>
                        <Label>{t('commercial.admin.settings.sellMultiplier')}</Label>
                        <Input
                          type='number'
                          step='0.05'
                          value={numInputs.sell_price_multiplier}
                          onChange={(e) => setNumInputs({ ...numInputs, sell_price_multiplier: e.target.value })}
                        />
                      </div>
                      <div className='space-y-1.5'>
                        <Label>{t('commercial.admin.settings.cnyPerUsd')}</Label>
                        <Input
                          type='number'
                          step='0.05'
                          value={numInputs.cny_per_usd}
                          onChange={(e) => setNumInputs({ ...numInputs, cny_per_usd: e.target.value })}
                        />
                      </div>
                      <div className='space-y-1.5'>
                        <Label>{t('commercial.admin.settings.welcomeCreditUsd')}</Label>
                        <Input
                          type='number'
                          step='0.5'
                          value={numInputs.welcome_credit_usd}
                          onChange={(e) => setNumInputs({ ...numInputs, welcome_credit_usd: e.target.value })}
                        />
                      </div>
                      <div className='space-y-1.5'>
                        <Label>{t('commercial.admin.settings.minReserveUsd')}</Label>
                        <Input
                          type='number'
                          step='0.005'
                          value={numInputs.min_reserve_usd}
                          onChange={(e) => setNumInputs({ ...numInputs, min_reserve_usd: e.target.value })}
                        />
                      </div>
                      <div className='space-y-1.5'>
                        <Label>{t('commercial.admin.settings.fallbackPer1kUsd')}</Label>
                        <Input
                          type='number'
                          step='0.0005'
                          value={numInputs.fallback_per_1k_usd}
                          onChange={(e) => setNumInputs({ ...numInputs, fallback_per_1k_usd: e.target.value })}
                        />
                      </div>
                    </div>

                    <div className='grid gap-4 border-t pt-4 sm:grid-cols-2 lg:grid-cols-4'>
                      <div className='flex items-center justify-between rounded-md border p-3'>
                        <Label>{t('commercial.admin.settings.rebateEnabled')}</Label>
                        <Switch
                          checked={settingsDraft.invite_rebate_enabled}
                          onCheckedChange={(v) => setSettingsDraft({ ...settingsDraft, invite_rebate_enabled: v })}
                        />
                      </div>
                      <div className='space-y-1.5'>
                        <Label>{t('commercial.admin.settings.rebateMode')}</Label>
                        <div className='flex gap-2'>
                          <Button
                            type='button'
                            size='sm'
                            variant={settingsDraft.invite_rebate_mode !== 'fixed' ? 'default' : 'outline'}
                            onClick={() => setSettingsDraft({ ...settingsDraft, invite_rebate_mode: 'percent' })}
                          >
                            {t('commercial.admin.settings.rebateModePercent')}
                          </Button>
                          <Button
                            type='button'
                            size='sm'
                            variant={settingsDraft.invite_rebate_mode === 'fixed' ? 'default' : 'outline'}
                            onClick={() => setSettingsDraft({ ...settingsDraft, invite_rebate_mode: 'fixed' })}
                          >
                            {t('commercial.admin.settings.rebateModeFixed')}
                          </Button>
                        </div>
                      </div>
                      <div className='space-y-1.5'>
                        <Label>{t('commercial.admin.settings.rebatePercent')}</Label>
                        <Input
                          type='number'
                          step='1'
                          disabled={settingsDraft.invite_rebate_mode === 'fixed'}
                          value={numInputs.invite_rebate_percent}
                          onChange={(e) => setNumInputs({ ...numInputs, invite_rebate_percent: e.target.value })}
                        />
                      </div>
                      <div className='space-y-1.5'>
                        <Label>{t('commercial.admin.settings.rebateFixedUsd')}</Label>
                        <Input
                          type='number'
                          step='0.5'
                          disabled={settingsDraft.invite_rebate_mode !== 'fixed'}
                          value={numInputs.invite_rebate_fixed_usd}
                          onChange={(e) => setNumInputs({ ...numInputs, invite_rebate_fixed_usd: e.target.value })}
                        />
                      </div>
                    </div>
                  </CardContent>
                </Card>

                <Card>
                  <CardHeader>
                    <CardTitle>{t('commercial.admin.settings.paymentSection')}</CardTitle>
                    <CardDescription>{t('commercial.admin.settings.secretHint')}</CardDescription>
                  </CardHeader>
                  <CardContent className='space-y-6'>
                    {/* Sandbox */}
                    <div className='flex items-center justify-between rounded-md border p-3'>
                      <Label>{t('commercial.admin.settings.sandboxEnabled')}</Label>
                      <Switch
                        checked={settingsDraft.payment.sandbox_enabled}
                        onCheckedChange={(v) =>
                          setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, sandbox_enabled: v } })
                        }
                      />
                    </div>

                    {/* EasyPay */}
                    <div className='space-y-3 rounded-lg border p-4'>
                      <div className='flex items-center justify-between'>
                        <Label className='text-sm font-semibold'>{t('commercial.admin.settings.easypayEnabled')}</Label>
                        <Switch
                          checked={settingsDraft.payment.easypay_enabled}
                          onCheckedChange={(v) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, easypay_enabled: v } })
                          }
                        />
                      </div>
                      <div className='grid gap-3 sm:grid-cols-3'>
                        <Input
                          placeholder={t('commercial.admin.settings.easypayBaseUrl')}
                          value={settingsDraft.payment.easypay_base_url}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, easypay_base_url: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.easypayPid')}
                          value={settingsDraft.payment.easypay_pid}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, easypay_pid: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.easypayKey')}
                          value={settingsDraft.payment.easypay_key ?? ''}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, easypay_key: e.target.value } })
                          }
                        />
                      </div>
                      <div className='flex gap-6'>
                        <label className='flex items-center gap-2 text-xs'>
                          <Switch
                            checked={settingsDraft.payment.easypay_alipay}
                            onCheckedChange={(v) =>
                              setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, easypay_alipay: v } })
                            }
                          />
                          {t('commercial.admin.settings.easypayAlipay')}
                        </label>
                        <label className='flex items-center gap-2 text-xs'>
                          <Switch
                            checked={settingsDraft.payment.easypay_wechat}
                            onCheckedChange={(v) =>
                              setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, easypay_wechat: v } })
                            }
                          />
                          {t('commercial.admin.settings.easypayWechat')}
                        </label>
                      </div>
                    </div>

                    {/* Alipay Official */}
                    <div className='space-y-3 rounded-lg border p-4'>
                      <div className='flex items-center justify-between'>
                        <Label className='text-sm font-semibold'>{t('commercial.admin.settings.alipayEnabled')}</Label>
                        <Switch
                          checked={settingsDraft.payment.alipay_enabled}
                          onCheckedChange={(v) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, alipay_enabled: v } })
                          }
                        />
                      </div>
                      <div className='grid gap-3 sm:grid-cols-3'>
                        <Input
                          placeholder={t('commercial.admin.settings.alipayAppId')}
                          value={settingsDraft.payment.alipay_app_id}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, alipay_app_id: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.alipayPrivateKey')}
                          value={settingsDraft.payment.alipay_private_key ?? ''}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, alipay_private_key: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.alipayPublicKey')}
                          value={settingsDraft.payment.alipay_public_key ?? ''}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, alipay_public_key: e.target.value } })
                          }
                        />
                      </div>
                    </div>

                    {/* WeChat Official */}
                    <div className='space-y-3 rounded-lg border p-4'>
                      <div className='flex items-center justify-between'>
                        <Label className='text-sm font-semibold'>{t('commercial.admin.settings.wechatEnabled')}</Label>
                        <Switch
                          checked={settingsDraft.payment.wechat_enabled}
                          onCheckedChange={(v) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, wechat_enabled: v } })
                          }
                        />
                      </div>
                      <div className='grid gap-3 sm:grid-cols-3'>
                        <Input
                          placeholder={t('commercial.admin.settings.wechatAppId')}
                          value={settingsDraft.payment.wechat_app_id}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, wechat_app_id: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.wechatMchId')}
                          value={settingsDraft.payment.wechat_mch_id}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, wechat_mch_id: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.wechatSerialNo')}
                          value={settingsDraft.payment.wechat_serial_no}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, wechat_serial_no: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.wechatApiV3Key')}
                          value={settingsDraft.payment.wechat_apiv3_key ?? ''}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, wechat_apiv3_key: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.wechatPrivateKey')}
                          value={settingsDraft.payment.wechat_private_key ?? ''}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, wechat_private_key: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.wechatPlatformPub')}
                          value={settingsDraft.payment.wechat_platform_pub ?? ''}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, wechat_platform_pub: e.target.value } })
                          }
                        />
                      </div>
                    </div>

                    {/* Stripe */}
                    <div className='space-y-3 rounded-lg border p-4'>
                      <div className='flex items-center justify-between'>
                        <Label className='text-sm font-semibold'>{t('commercial.admin.settings.stripeEnabled')}</Label>
                        <Switch
                          checked={settingsDraft.payment.stripe_enabled}
                          onCheckedChange={(v) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, stripe_enabled: v } })
                          }
                        />
                      </div>
                      <div className='grid gap-3 sm:grid-cols-2'>
                        <Input
                          placeholder={t('commercial.admin.settings.stripeSecretKey')}
                          value={settingsDraft.payment.stripe_secret_key ?? ''}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, stripe_secret_key: e.target.value } })
                          }
                        />
                        <Input
                          placeholder={t('commercial.admin.settings.stripeWebhookSecret')}
                          value={settingsDraft.payment.stripe_webhook_secret ?? ''}
                          onChange={(e) =>
                            setSettingsDraft({ ...settingsDraft, payment: { ...settingsDraft.payment, stripe_webhook_secret: e.target.value } })
                          }
                        />
                      </div>
                    </div>

                    <Button className='gap-1.5' disabled={saveSettingsMutation.isPending} onClick={() => saveSettingsMutation.mutate()}>
                      <Save className='size-4' />
                      {saveSettingsMutation.isPending ? t('commercial.admin.settings.saving') : t('commercial.admin.settings.saveBtn')}
                    </Button>
                  </CardContent>
                </Card>
              </>
            )}
          </TabsContent>
        </Tabs>

        {/* Manual Wallet Adjustment Dialog */}
        <Dialog open={Boolean(adjustTarget)} onOpenChange={(open) => !open && setAdjustTarget(null)}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>
                {t('commercial.admin.wallets.adjustTitle')} ({adjustTarget?.user_email || `#${adjustTarget?.user_id}`})
              </DialogTitle>
            </DialogHeader>
            <div className='space-y-4 py-2'>
              <div className='space-y-1.5'>
                <Label>{t('commercial.admin.wallets.deltaLabel')}</Label>
                <Input type='number' step='0.5' value={adjustDelta} onChange={(e) => setAdjustDelta(e.target.value)} />
              </div>
              <div className='space-y-1.5'>
                <Label>{t('commercial.admin.wallets.noteLabel')}</Label>
                <Input value={adjustNote} onChange={(e) => setAdjustNote(e.target.value)} />
              </div>
            </div>
            <DialogFooter>
              <Button variant='outline' onClick={() => setAdjustTarget(null)}>
                {t('common.buttons.cancel', { defaultValue: 'Cancel' })}
              </Button>
              <Button disabled={adjustMutation.isPending} onClick={() => adjustMutation.mutate()}>
                {t('common.buttons.confirm', { defaultValue: 'Confirm' })}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>

        {/* Confirm Plan Deletion Dialog */}
        <AlertDialog open={Boolean(planToDelete)} onOpenChange={(open) => !open && setPlanToDelete(null)}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>{t('commercial.admin.plans.deleteConfirmTitle')}</AlertDialogTitle>
              <AlertDialogDescription>
                {t('commercial.admin.plans.deleteConfirmDesc')} ({planToDelete?.slug})
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>{t('common.buttons.cancel', { defaultValue: 'Cancel' })}</AlertDialogCancel>
              <AlertDialogAction
                onClick={() => {
                  if (planToDelete) {
                    deletePlanMutation.mutate(planToDelete.id);
                    setPlanToDelete(null);
                  }
                }}
              >
                {t('commercial.admin.plans.deleteBtn')}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </Main>
    </>
  );
}
