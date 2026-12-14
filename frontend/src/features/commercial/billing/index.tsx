// 职责: 实现用户端商业化钱包与计费中心：余额与在途预扣展示、支付宝/微信/易支付/Stripe 充值下单、套餐订阅、兑换码核销与邀请返佣 (/billing)。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/routes/_authenticated/billing/index.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json

import { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { BookOpen, Check, Copy, CreditCard, Download, ExternalLink, Gift, KeyRound, Layers, RefreshCw, Share2, Terminal, Wallet } from 'lucide-react';
import { toast } from 'sonner';
import { Header } from '@/components/layout/header';
import { Main } from '@/components/layout/main';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Progress } from '@/components/ui/progress';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { usePublicBrand } from '@/config/brand';
import { appPath } from '@/lib/app-path';
import { commercialUserApi, formatCNY, formatUSD, microToUSD, type CommercialOrder } from '../api';
import { downloadSafeCsv } from '../csv';

const PRESET_AMOUNTS = [5, 10, 20, 50, 100];
const PAGE_SIZE = 20;

function safeHttpUrl(raw?: string): string | null {
  if (!raw) return null;
  try {
    const parsed = new URL(raw);
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return parsed.toString();
    }
    return null;
  } catch {
    return null;
  }
}

export default function BillingConsole() {
  const { t, i18n } = useTranslation();
  const isZh = (i18n.resolvedLanguage || i18n.language || '').toLowerCase().startsWith('zh');
  const { apiBaseUrl } = usePublicBrand();
  const queryClient = useQueryClient();

  const [amountUsd, setAmountUsd] = useState<string>('10');
  const [selectedChannelIdx, setSelectedChannelIdx] = useState<number>(0);
  const [latestOrder, setLatestOrder] = useState<CommercialOrder | null>(null);
  const [ledgerFilter, setLedgerFilter] = useState<string>('');
  const [ledgerPage, setLedgerPage] = useState<number>(0);
  const [ordersPage, setOrdersPage] = useState<number>(0);
  const [redeemInput, setRedeemInput] = useState<string>('');
  const [copiedInvite, setCopiedInvite] = useState(false);
  const [copiedEndpoint, setCopiedEndpoint] = useState(false);

  const walletQuery = useQuery({
    queryKey: ['commercial', 'wallet'],
    queryFn: () => commercialUserApi.getWallet(),
  });
  const channelsQuery = useQuery({
    queryKey: ['commercial', 'payment-channels'],
    queryFn: () => commercialUserApi.listPaymentChannels(),
  });
  const ledgerQuery = useQuery({
    queryKey: ['commercial', 'ledger', ledgerFilter, ledgerPage],
    queryFn: () => commercialUserApi.listLedger(ledgerFilter, PAGE_SIZE, ledgerPage * PAGE_SIZE),
  });
  const plansQuery = useQuery({
    queryKey: ['commercial', 'plans'],
    queryFn: () => commercialUserApi.listPlans(),
  });
  const ordersQuery = useQuery({
    queryKey: ['commercial', 'my-orders', ordersPage],
    queryFn: () => commercialUserApi.listOrders(PAGE_SIZE, ordersPage * PAGE_SIZE),
  });
  const invitesQuery = useQuery({
    queryKey: ['commercial', 'invites'],
    queryFn: () => commercialUserApi.getInvites(),
  });

  const refreshAll = () => {
    void queryClient.invalidateQueries({ queryKey: ['commercial'] });
  };

  const createOrderMutation = useMutation({
    mutationFn: () => {
      const channels = channelsQuery.data?.items ?? [];
      const ch = channels[selectedChannelIdx];
      if (!ch) throw new Error(t('commercial.billing.topup.noChannels'));
      const num = parseFloat(amountUsd);
      if (Number.isNaN(num) || num < 0.5) throw new Error(t('commercial.billing.topup.minAmountError'));
      return commercialUserApi.createOrder({
        order_type: 'topup',
        amount_usd: num,
        provider: ch.provider,
        pay_channel: ch.pay_channel,
      });
    },
    onSuccess: (ord) => {
      setLatestOrder(ord);
      toast.success(t('commercial.billing.topup.orderCreated', { orderNo: ord.order_no }));
      refreshAll();
    },
    onError: (err: Error) => toast.error(err.message),
  });

  const sandboxPayMutation = useMutation({
    mutationFn: (orderNo: string) => commercialUserApi.sandboxPayOrder(orderNo),
    onSuccess: (res) => {
      setLatestOrder(res.order);
      toast.success(t('commercial.billing.topup.sandboxPaid'));
      refreshAll();
    },
    onError: (err: Error) => toast.error(err.message),
  });

  const subscribeMutation = useMutation({
    mutationFn: (planId: number) => commercialUserApi.subscribePlan(planId),
    onSuccess: () => {
      toast.success(t('commercial.billing.plans.subscribedSuccess'));
      refreshAll();
    },
    onError: (err: Error) => toast.error(err.message),
  });

  const redeemMutation = useMutation({
    mutationFn: () => commercialUserApi.claimRedeemCode(redeemInput.trim()),
    onSuccess: (res) => {
      setRedeemInput('');
      toast.success(t('commercial.billing.redeem.success', { amount: formatUSD(res.credited_micro, 2) }));
      refreshAll();
    },
    onError: (err: Error) => toast.error(err.message),
  });

  const dash = walletQuery.data;
  const wallet = dash?.wallet;
  const sub = dash?.subscription;
  const cnyPerUsd = dash?.cny_per_usd ?? 7.2;
  const channels = channelsQuery.data?.items ?? [];
  const plans = plansQuery.data?.items ?? [];
  const orders = ordersQuery.data?.items ?? [];
  const ordersTotal = ordersQuery.data?.total ?? 0;
  const ledgerItems = ledgerQuery.data?.items ?? [];
  const ledgerTotal = ledgerQuery.data?.total ?? 0;
  const invites = invitesQuery.data;

  const estCny = (() => {
    const n = parseFloat(amountUsd);
    return Number.isNaN(n) || n <= 0 ? '0.00' : (n * cnyPerUsd).toFixed(2);
  })();

  const inviteLink =
    typeof window !== 'undefined' && invites?.invite_code
      ? `${window.location.origin}${appPath('/sign-up')}?ref=${invites.invite_code}`
      : '';

  const copyInviteLink = () => {
    if (!inviteLink) return;
    void navigator.clipboard.writeText(inviteLink);
    setCopiedInvite(true);
    toast.success(t('commercial.portal.docs.copied'));
    setTimeout(() => setCopiedInvite(false), 1800);
  };

  const endpointUrl = `${apiBaseUrl || (typeof window !== 'undefined' ? window.location.origin : '')}/v1`;
  const copyEndpoint = () => {
    void navigator.clipboard.writeText(endpointUrl);
    setCopiedEndpoint(true);
    toast.success(t('commercial.portal.docs.copied'));
    setTimeout(() => setCopiedEndpoint(false), 1800);
  };

  const exportLedgerCsv = () => {
    downloadSafeCsv(
      `ai-routers-ledger-${new Date().toISOString().slice(0, 10)}.csv`,
      ['Time', 'Type', 'Delta (USD)', 'Balance After (USD)', 'Model', 'Ref ID', 'Note'],
      ledgerItems.map((e) => [
        new Date(e.created_at).toISOString(),
        e.entry_type,
        microToUSD(e.delta_micro).toFixed(6),
        microToUSD(e.balance_after_micro).toFixed(6),
        e.model_id || '',
        e.ref_id || '',
        e.note || '',
      ])
    );
    toast.success(t('commercial.billing.quickConnect.exported'));
  };

  // The API omits a zero quota.
  const dailyQuota = sub?.daily_quota_micro ?? 0;
  const monthlyQuota = sub?.monthly_quota_micro ?? 0;
  const dailyPct = sub && dailyQuota > 0 ? Math.min(100, Math.round((sub.daily_used_micro / dailyQuota) * 100)) : 0;
  const monthlyPct = sub && monthlyQuota > 0 ? Math.min(100, Math.round((sub.period_used_micro / monthlyQuota) * 100)) : 0;

  return (
    <>
      <Header fixed />
      <Main>
        <div className='mb-6 flex flex-wrap items-center justify-between gap-3'>
          <div>
            <h1 className='text-2xl font-semibold tracking-tight'>{t('commercial.billing.title')}</h1>
            <p className='text-muted-foreground mt-0.5 text-sm'>{t('commercial.billing.subtitle')}</p>
          </div>
          <Button variant='outline' size='sm' className='gap-1.5' onClick={refreshAll}>
            <RefreshCw className='size-3.5' />
            {t('common.buttons.refresh', { defaultValue: 'Refresh' })}
          </Button>
        </div>

        {/* Summary KPI Strip */}
        <div className='mb-5 grid gap-4 sm:grid-cols-2 lg:grid-cols-4'>
          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0 pb-2'>
              <CardTitle className='text-muted-foreground font-mono text-[11px] font-medium uppercase'>
                {t('commercial.billing.cards.availableBalance')}
              </CardTitle>
              <Wallet className='text-muted-foreground size-4' />
            </CardHeader>
            <CardContent>
              <div className='font-mono text-2xl font-semibold tabular-nums'>{formatUSD(wallet?.available_micro, 4)}</div>
              <p className='text-muted-foreground mt-1 font-mono text-xs tabular-nums'>
                ≈ ¥{(microToUSD(wallet?.available_micro) * cnyPerUsd).toFixed(2)} CNY
                {(wallet?.inflight_micro ?? 0) > 0 && (
                  <span className='ml-2 text-amber-600'>
                    ({t('commercial.billing.cards.inflightReserved')}: {formatUSD(wallet?.inflight_micro, 4)})
                  </span>
                )}
              </p>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0 pb-2'>
              <CardTitle className='text-muted-foreground font-mono text-[11px] font-medium uppercase'>
                {t('commercial.billing.cards.totalRecharged')}
              </CardTitle>
              <CreditCard className='text-muted-foreground size-4' />
            </CardHeader>
            <CardContent>
              <div className='font-mono text-2xl font-semibold tabular-nums'>{formatUSD(wallet?.total_recharged_micro, 2)}</div>
              <p className='text-muted-foreground mt-1 font-mono text-xs tabular-nums'>
                {t('commercial.billing.cards.totalConsumed')}: {formatUSD(wallet?.total_consumed_micro, 4)}
              </p>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0 pb-2'>
              <CardTitle className='text-muted-foreground font-mono text-[11px] font-medium uppercase'>
                {t('commercial.billing.cards.activePlan')}
              </CardTitle>
              <Layers className='text-muted-foreground size-4' />
            </CardHeader>
            <CardContent>
              <div className='truncate text-lg font-semibold tracking-tight'>
                {sub ? (isZh ? sub.plan_name_zh : sub.plan_name_en) : t('commercial.billing.cards.noActivePlan')}
              </div>
              <p className='text-muted-foreground mt-1 text-xs'>
                {sub
                  ? `${t('commercial.billing.cards.planRemaining')}: ${formatUSD(dash?.subscription_remaining_micro, 2)}`
                  : t('commercial.billing.plans.insufficientHint')}
              </p>
            </CardContent>
          </Card>

          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0 pb-2'>
              <CardTitle className='text-muted-foreground font-mono text-[11px] font-medium uppercase'>
                {t('commercial.billing.invites.totalRebates')}
              </CardTitle>
              <Share2 className='text-muted-foreground size-4' />
            </CardHeader>
            <CardContent>
              <div className='font-mono text-2xl font-semibold tabular-nums'>{formatUSD(invites?.total_rebate_micro, 2)}</div>
              <p className='text-muted-foreground mt-1 text-xs'>
                {t('commercial.billing.invites.invitedUsers')}: <span className='font-mono tabular-nums'>{invites?.invited_count ?? 0}</span>
              </p>
            </CardContent>
          </Card>
        </div>

        {/* Active Plan Quota Progress & Quick API Connection Strip */}
        <div className='mb-6 grid gap-4 lg:grid-cols-12'>
          <Card className={sub ? 'lg:col-span-7' : 'lg:col-span-12'}>
            <CardContent className='flex flex-col justify-between gap-3 py-4 sm:flex-row sm:items-center'>
              <div className='min-w-0'>
                <div className='text-muted-foreground flex items-center gap-1.5 font-mono text-[11px] uppercase'>
                  <Terminal className='size-3.5' />
                  {t('commercial.billing.quickConnect.title')}
                </div>
                <div className='mt-1 flex items-center gap-2'>
                  <code className='bg-secondary truncate rounded px-2 py-0.5 font-mono text-xs'>{endpointUrl}</code>
                  <Button variant='ghost' size='icon' className='size-7 shrink-0' onClick={copyEndpoint}>
                    {copiedEndpoint ? <Check className='size-3.5 text-emerald-500' /> : <Copy className='size-3.5' />}
                  </Button>
                </div>
              </div>
              <div className='flex shrink-0 flex-wrap gap-2'>
                <Link to='/project/api-keys'>
                  <Button size='sm' variant='outline' className='h-8 gap-1.5 text-xs'>
                    <KeyRound className='size-3.5' />
                    {t('commercial.billing.quickConnect.manageKeys')}
                  </Button>
                </Link>
                <Link to='/portal'>
                  <Button size='sm' variant='ghost' className='h-8 gap-1.5 text-xs'>
                    <BookOpen className='size-3.5' />
                    {t('commercial.billing.quickConnect.viewDocs')}
                  </Button>
                </Link>
              </div>
            </CardContent>
          </Card>

          {sub && (
            <Card className='lg:col-span-5'>
              <CardContent className='space-y-3 py-4'>
                {dailyQuota > 0 && (
                  <div className='space-y-1'>
                    <div className='flex justify-between text-xs'>
                      <span className='text-muted-foreground'>{t('commercial.billing.plans.dailyProgress')}</span>
                      <span className='font-mono tabular-nums'>
                        {formatUSD(sub.daily_used_micro, 2)} / {formatUSD(dailyQuota, 2)} ({dailyPct}%)
                      </span>
                    </div>
                    <Progress value={dailyPct} className='h-1.5' />
                  </div>
                )}
                {monthlyQuota > 0 && (
                  <div className='space-y-1'>
                    <div className='flex justify-between text-xs'>
                      <span className='text-muted-foreground'>{t('commercial.billing.plans.monthlyProgress')}</span>
                      <span className='font-mono tabular-nums'>
                        {formatUSD(sub.period_used_micro, 2)} / {formatUSD(monthlyQuota, 2)} ({monthlyPct}%)
                      </span>
                    </div>
                    <Progress value={monthlyPct} className='h-1.5' />
                  </div>
                )}
              </CardContent>
            </Card>
          )}
        </div>

        <Tabs defaultValue='wallet' className='space-y-6'>
          <TabsList className='flex-wrap'>
            <TabsTrigger value='wallet'>{t('commercial.billing.tabs.wallet')}</TabsTrigger>
            <TabsTrigger value='plans'>{t('commercial.billing.tabs.plans')}</TabsTrigger>
            <TabsTrigger value='orders'>{t('commercial.billing.tabs.orders')}</TabsTrigger>
            <TabsTrigger value='redeem'>{t('commercial.billing.tabs.redeem')}</TabsTrigger>
            <TabsTrigger value='invites'>{t('commercial.billing.tabs.invites')}</TabsTrigger>
          </TabsList>

          {/* TAB 1: Wallet & Top-Up + Ledger */}
          <TabsContent value='wallet' className='space-y-6'>
            <Card>
              <CardHeader>
                <CardTitle>{t('commercial.billing.topup.title')}</CardTitle>
                <CardDescription>{t('commercial.billing.topup.subtitle')}</CardDescription>
              </CardHeader>
              <CardContent className='space-y-5'>
                <div className='flex flex-wrap gap-2'>
                  {PRESET_AMOUNTS.map((amt) => (
                    <Button
                      key={amt}
                      type='button'
                      size='sm'
                      variant={amountUsd === String(amt) ? 'default' : 'outline'}
                      onClick={() => setAmountUsd(String(amt))}
                    >
                      ${amt}
                    </Button>
                  ))}
                </div>

                <div className='grid gap-4 sm:grid-cols-2'>
                  <div className='space-y-2'>
                    <Label>{t('commercial.billing.topup.amountLabel')}</Label>
                    <Input type='number' min='0.5' step='0.5' value={amountUsd} onChange={(e) => setAmountUsd(e.target.value)} />
                    <p className='text-muted-foreground text-xs'>
                      {t('commercial.billing.topup.estimatedCny')}: <span className='font-semibold'>¥{estCny}</span>
                    </p>
                  </div>

                  <div className='space-y-2'>
                    <Label>{t('commercial.billing.topup.channelLabel')}</Label>
                    {channels.length === 0 ? (
                      <p className='text-muted-foreground rounded-md border border-dashed p-3 text-xs'>
                        {t('commercial.billing.topup.noChannels')}
                      </p>
                    ) : (
                      <div className='flex flex-wrap gap-2'>
                        {channels.map((ch, idx) => (
                          <Button
                            key={`${ch.provider}-${ch.pay_channel}`}
                            type='button'
                            size='sm'
                            variant={selectedChannelIdx === idx ? 'default' : 'outline'}
                            onClick={() => setSelectedChannelIdx(idx)}
                          >
                            {isZh ? ch.label_zh : ch.label_en}
                          </Button>
                        ))}
                      </div>
                    )}
                  </div>
                </div>

                <Button
                  disabled={channels.length === 0 || createOrderMutation.isPending}
                  onClick={() => createOrderMutation.mutate()}
                >
                  {createOrderMutation.isPending ? t('commercial.billing.topup.creating') : t('commercial.billing.topup.submit')}
                </Button>

                {latestOrder && (
                  <div className='bg-muted/40 space-y-3 rounded-lg border p-4 text-sm'>
                    <div className='flex flex-wrap items-center justify-between gap-2'>
                      <span className='font-mono font-semibold'>{latestOrder.order_no}</span>
                      <Badge variant={latestOrder.status === 'paid' ? 'default' : 'secondary'}>
                        {t(`commercial.billing.orders.statuses.${latestOrder.status}`, { defaultValue: latestOrder.status })}
                      </Badge>
                    </div>
                    {latestOrder.status === 'pending' && (
                      <div className='flex flex-wrap items-center gap-3'>
                        {safeHttpUrl(latestOrder.pay_url) && latestOrder.provider !== 'sandbox' && (
                          <a href={safeHttpUrl(latestOrder.pay_url)!} target='_blank' rel='noopener noreferrer'>
                            <Button size='sm' className='gap-1.5'>
                              {t('commercial.billing.topup.openPayUrl')}
                              <ExternalLink className='size-3.5' />
                            </Button>
                          </a>
                        )}
                        {latestOrder.qr_code && latestOrder.provider !== 'sandbox' && (
                          <div className='w-full text-xs'>
                            <div className='text-muted-foreground mb-1'>{t('commercial.billing.topup.qrHint')}</div>
                            <code className='bg-background block break-all rounded border p-2'>{latestOrder.qr_code}</code>
                          </div>
                        )}
                        {latestOrder.provider === 'sandbox' && (
                          <Button
                            size='sm'
                            variant='default'
                            disabled={sandboxPayMutation.isPending}
                            onClick={() => sandboxPayMutation.mutate(latestOrder.order_no)}
                          >
                            {t('commercial.billing.topup.sandboxConfirm')}
                          </Button>
                        )}
                      </div>
                    )}
                  </div>
                )}
              </CardContent>
            </Card>

            {/* Account Ledger Table */}
            <Card>
              <CardHeader className='flex flex-col justify-between gap-3 sm:flex-row sm:items-center'>
                <div>
                  <CardTitle>{t('commercial.billing.ledger.title')}</CardTitle>
                  <CardDescription>{t('commercial.billing.ledger.subtitle')}</CardDescription>
                </div>
                <div className='flex flex-wrap items-center gap-1.5'>
                  {['', 'topup', 'usage', 'redeem', 'invite_rebate', 'plan_purchase'].map((tp) => (
                    <Button
                      key={tp || 'all'}
                      size='sm'
                      variant={ledgerFilter === tp ? 'default' : 'outline'}
                      onClick={() => {
                        setLedgerFilter(tp);
                        setLedgerPage(0);
                      }}
                    >
                      {tp ? t(`commercial.billing.ledger.types.${tp}`, { defaultValue: tp }) : t('commercial.billing.ledger.allTypes')}
                    </Button>
                  ))}
                  {ledgerItems.length > 0 && (
                    <Button size='sm' variant='outline' className='gap-1.5' onClick={exportLedgerCsv}>
                      <Download className='size-3.5' />
                      {t('commercial.billing.quickConnect.exportCsv')}
                    </Button>
                  )}
                </div>
              </CardHeader>
              <CardContent>
                <div className='overflow-x-auto rounded-md border'>
                  <table className='w-full text-left text-sm'>
                    <thead className='bg-muted/50 border-b text-xs'>
                      <tr>
                        <th className='px-3 py-2.5'>{t('commercial.billing.ledger.time')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.ledger.type')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.ledger.delta')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.ledger.balanceAfter')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.ledger.model')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.ledger.note')}</th>
                      </tr>
                    </thead>
                    <tbody className='divide-y'>
                      {ledgerItems.length === 0 ? (
                        <tr>
                          <td colSpan={6} className='text-muted-foreground px-3 py-8 text-center'>
                            {t('commercial.billing.ledger.empty')}
                          </td>
                        </tr>
                      ) : (
                        ledgerItems.map((item) => (
                          <tr key={item.id}>
                            <td className='text-muted-foreground px-3 py-2.5 font-mono text-xs'>
                              {new Date(item.created_at).toLocaleString()}
                            </td>
                            <td className='px-3 py-2.5'>
                              <Badge variant='outline'>
                                {t(`commercial.billing.ledger.types.${item.entry_type}`, { defaultValue: item.entry_type })}
                              </Badge>
                            </td>
                            <td
                              className={`px-3 py-2.5 font-mono text-xs font-semibold ${
                                item.delta_micro > 0
                                  ? 'text-emerald-600 dark:text-emerald-400'
                                  : item.delta_micro < 0
                                    ? 'text-rose-600 dark:text-rose-400'
                                    : ''
                              }`}
                            >
                              {item.delta_micro > 0 ? '+' : ''}
                              {formatUSD(item.delta_micro, 4)}
                            </td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(item.balance_after_micro, 4)}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{item.model_id || item.ref_id || '-'}</td>
                            <td className='text-muted-foreground max-w-xs truncate px-3 py-2.5 text-xs'>{item.note}</td>
                          </tr>
                        ))
                      )}
                    </tbody>
                  </table>
                </div>
                {ledgerTotal > PAGE_SIZE && (
                  <div className='mt-3 flex items-center justify-between text-xs'>
                    <span className='text-muted-foreground font-mono tabular-nums'>
                      {t('commercial.admin.pagination.showing', {
                        from: ledgerPage * PAGE_SIZE + 1,
                        to: Math.min((ledgerPage + 1) * PAGE_SIZE, ledgerTotal),
                        total: ledgerTotal,
                      })}
                    </span>
                    <div className='flex gap-2'>
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={ledgerPage === 0}
                        onClick={() => setLedgerPage((p) => Math.max(0, p - 1))}
                      >
                        {t('commercial.admin.pagination.prev')}
                      </Button>
                      <Button
                        size='sm'
                        variant='outline'
                        className='h-7 text-xs'
                        disabled={(ledgerPage + 1) * PAGE_SIZE >= ledgerTotal}
                        onClick={() => setLedgerPage((p) => p + 1)}
                      >
                        {t('commercial.admin.pagination.next')}
                      </Button>
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
          </TabsContent>

          {/* TAB 2: Subscription Plans */}
          <TabsContent value='plans' className='space-y-6'>
            {sub && (
              <Card className='border-primary/40 bg-primary/5'>
                <CardHeader className='py-4'>
                  <div className='flex flex-wrap items-center justify-between gap-2'>
                    <div>
                      <CardTitle className='text-base'>
                        {t('commercial.billing.plans.currentActive')}: {isZh ? sub.plan_name_zh : sub.plan_name_en}
                      </CardTitle>
                      <CardDescription className='mt-0.5 font-mono text-xs tabular-nums'>
                        {t('commercial.billing.cards.planRemaining')}: {formatUSD(dash?.subscription_remaining_micro, 2)}
                      </CardDescription>
                    </div>
                    <Badge>
                      {t('commercial.billing.cards.expiresAt')}: {new Date(sub.expires_at).toLocaleDateString()}
                    </Badge>
                  </div>
                </CardHeader>
              </Card>
            )}

            <div className='grid gap-5 md:grid-cols-3'>
              {plans.map((plan) => (
                <Card key={plan.id}>
                  <CardHeader>
                    <CardTitle>{isZh ? plan.name_zh : plan.name_en}</CardTitle>
                    <CardDescription>{isZh ? plan.desc_zh : plan.desc_en}</CardDescription>
                    <div className='pt-2'>
                      <span className='text-2xl font-bold'>{formatUSD(plan.price_micro, 2)}</span>
                      <span className='text-muted-foreground ml-1 text-xs'>
                        {t('commercial.portal.pricing.perPeriod', { days: plan.duration_days })}
                      </span>
                    </div>
                  </CardHeader>
                  <CardContent className='space-y-4'>
                    <div className='space-y-1.5 text-sm'>
                      <div className='flex justify-between'>
                        <span className='text-muted-foreground'>{t('commercial.portal.pricing.dailyQuota')}</span>
                        <span className='font-medium'>
                          {plan.daily_quota_micro > 0 ? formatUSD(plan.daily_quota_micro, 2) : t('commercial.portal.pricing.unlimited')}
                        </span>
                      </div>
                      <div className='flex justify-between'>
                        <span className='text-muted-foreground'>{t('commercial.portal.pricing.monthlyQuota')}</span>
                        <span className='font-medium'>
                          {plan.monthly_quota_micro > 0 ? formatUSD(plan.monthly_quota_micro, 2) : t('commercial.portal.pricing.unlimited')}
                        </span>
                      </div>
                    </div>
                    <Button
                      className='w-full'
                      disabled={subscribeMutation.isPending}
                      onClick={() => subscribeMutation.mutate(plan.id)}
                    >
                      {subscribeMutation.isPending
                        ? t('commercial.billing.plans.subscribing')
                        : t('commercial.billing.plans.subscribeFromWallet')}
                    </Button>
                  </CardContent>
                </Card>
              ))}
            </div>
          </TabsContent>

          {/* TAB 3: My Orders */}
          <TabsContent value='orders'>
            <Card>
              <CardHeader>
                <CardTitle>{t('commercial.billing.orders.title')}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className='overflow-x-auto rounded-md border'>
                  <table className='w-full text-left text-sm'>
                    <thead className='bg-muted/50 border-b text-xs'>
                      <tr>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.orderNo')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.provider')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.amount')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.payable')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.status')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.createdAt')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.orders.action')}</th>
                      </tr>
                    </thead>
                    <tbody className='divide-y'>
                      {orders.length === 0 ? (
                        <tr>
                          <td colSpan={7} className='text-muted-foreground px-3 py-8 text-center'>
                            {t('commercial.billing.orders.empty')}
                          </td>
                        </tr>
                      ) : (
                        orders.map((ord) => (
                          <tr key={ord.id}>
                            <td className='px-3 py-2.5 font-mono text-xs'>{ord.order_no}</td>
                            <td className='px-3 py-2.5 text-xs uppercase'>{ord.provider} / {ord.pay_channel}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(ord.amount_micro, 2)}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>
                              {ord.currency === 'USD' ? formatUSD(ord.amount_micro, 2) : formatCNY(ord.pay_amount_cny_cents)}
                            </td>
                            <td className='px-3 py-2.5'>
                              <Badge variant={ord.status === 'paid' ? 'default' : 'secondary'}>
                                {t(`commercial.billing.orders.statuses.${ord.status}`, { defaultValue: ord.status })}
                              </Badge>
                            </td>
                            <td className='text-muted-foreground px-3 py-2.5 font-mono text-xs'>
                              {new Date(ord.created_at).toLocaleString()}
                            </td>
                            <td className='px-3 py-2.5'>
                              {ord.status === 'pending' && ord.provider === 'sandbox' && (
                                <Button
                                  size='sm'
                                  variant='outline'
                                  disabled={sandboxPayMutation.isPending}
                                  onClick={() => sandboxPayMutation.mutate(ord.order_no)}
                                >
                                  {t('commercial.billing.topup.sandboxConfirm')}
                                </Button>
                              )}
                              {ord.status === 'pending' && ord.provider !== 'sandbox' && safeHttpUrl(ord.pay_url) && (
                                <a href={safeHttpUrl(ord.pay_url)!} target='_blank' rel='noopener noreferrer'>
                                  <Button size='sm' variant='outline'>
                                    {t('commercial.billing.topup.openPayUrl')}
                                  </Button>
                                </a>
                              )}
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

          {/* TAB 4: Redeem Code */}
          <TabsContent value='redeem'>
            <Card className='max-w-xl'>
              <CardHeader>
                <CardTitle className='flex items-center gap-2'>
                  <Gift className='size-4' />
                  {t('commercial.billing.redeem.title')}
                </CardTitle>
                <CardDescription>{t('commercial.billing.redeem.subtitle')}</CardDescription>
              </CardHeader>
              <CardContent className='flex flex-col gap-3 sm:flex-row'>
                <Input
                  value={redeemInput}
                  onChange={(e) => setRedeemInput(e.target.value)}
                  placeholder={t('commercial.billing.redeem.placeholder')}
                  className='font-mono uppercase'
                />
                <Button disabled={!redeemInput.trim() || redeemMutation.isPending} onClick={() => redeemMutation.mutate()}>
                  {t('commercial.billing.redeem.submit')}
                </Button>
              </CardContent>
            </Card>
          </TabsContent>

          {/* TAB 5: Invites & Rebates */}
          <TabsContent value='invites' className='space-y-6'>
            <Card>
              <CardHeader>
                <CardTitle>{t('commercial.billing.invites.title')}</CardTitle>
                <CardDescription>{t('commercial.billing.invites.subtitle')}</CardDescription>
              </CardHeader>
              <CardContent className='space-y-4'>
                <div className='grid gap-4 sm:grid-cols-3'>
                  <div className='rounded-lg border p-4'>
                    <div className='text-muted-foreground text-xs'>{t('commercial.billing.invites.yourCode')}</div>
                    <div className='mt-1 font-mono text-xl font-bold'>{invites?.invite_code || '-'}</div>
                  </div>
                  <div className='rounded-lg border p-4'>
                    <div className='text-muted-foreground text-xs'>{t('commercial.billing.invites.invitedUsers')}</div>
                    <div className='mt-1 text-xl font-bold'>{invites?.invited_count ?? 0}</div>
                  </div>
                  <div className='rounded-lg border p-4'>
                    <div className='text-muted-foreground text-xs'>{t('commercial.billing.invites.rebateRate')}</div>
                    <div className='mt-1 text-xl font-bold'>
                      {invites?.rebate_enabled
                        ? invites.rebate_mode === 'fixed'
                          ? formatUSD(invites.rebate_fixed_micro, 2)
                          : `${invites.rebate_percent}%`
                        : t('commercial.billing.invites.rebateDisabled')}
                    </div>
                  </div>
                </div>

                {inviteLink && (
                  <div className='space-y-1.5'>
                    <Label>{t('commercial.billing.invites.yourLink')}</Label>
                    <div className='flex gap-2'>
                      <Input readOnly value={inviteLink} className='font-mono text-xs' />
                      <Button variant='outline' onClick={copyInviteLink} className='gap-1.5'>
                        {copiedInvite ? <Check className='size-4' /> : <Copy className='size-4' />}
                        {t('commercial.portal.docs.copy')}
                      </Button>
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>{t('commercial.billing.invites.historyTitle')}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className='overflow-x-auto rounded-md border'>
                  <table className='w-full text-left text-sm'>
                    <thead className='bg-muted/50 border-b text-xs'>
                      <tr>
                        <th className='px-3 py-2.5'>{t('commercial.billing.ledger.time')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.invites.invitee')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.invites.orderAmount')}</th>
                        <th className='px-3 py-2.5'>{t('commercial.billing.invites.rebateAmount')}</th>
                      </tr>
                    </thead>
                    <tbody className='divide-y'>
                      {(invites?.records ?? []).length === 0 ? (
                        <tr>
                          <td colSpan={4} className='text-muted-foreground px-3 py-8 text-center'>
                            {t('commercial.billing.invites.empty')}
                          </td>
                        </tr>
                      ) : (
                        (invites?.records ?? []).map((r) => (
                          <tr key={r.id}>
                            <td className='text-muted-foreground px-3 py-2.5 font-mono text-xs'>
                              {new Date(r.created_at).toLocaleString()}
                            </td>
                            <td className='px-3 py-2.5 text-xs'>{r.invitee_email || `#${r.invitee_user_id}`}</td>
                            <td className='px-3 py-2.5 font-mono text-xs'>{formatUSD(r.order_amount_micro, 2)}</td>
                            <td className='px-3 py-2.5 font-mono text-xs font-semibold text-emerald-600 dark:text-emerald-400'>
                              +{formatUSD(r.rebate_amount_micro, 4)}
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
        </Tabs>
      </Main>
    </>
  );
}
