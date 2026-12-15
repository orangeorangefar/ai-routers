// 职责: 用户钱包与计费中心 (/billing)：余额与套餐概览、充值与流水、套餐、订单、调用扣费明细、兑换码与邀请返佣。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/billing/order-panel.tsx
//   frontend/src/features/commercial/billing/plans-tab.tsx
//   frontend/src/routes/_authenticated/billing/index.tsx
//   frontend/src/components/layout/app-header.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   钱包查询键 ['commercial','wallet'] 与页头余额共用；支付、订阅、兑换后用 invalidateBilling 一起刷新。
//   加载中和加载失败不能显示 $0 或“暂无记录”，以免把故障看成真实余额。
//   支付网关回跳 /billing?order=<订单号>，进入页面时据此打开订单面板继续查询到账。
import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { getRouteApi, Link, useNavigate } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { BookOpen, KeyRound, RefreshCw, Terminal } from 'lucide-react';
import { usePublicBrand } from '@/config/brand';
import { Header } from '@/components/layout/header';
import { Main } from '@/components/layout/main';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Progress } from '@/components/ui/progress';
import { Skeleton } from '@/components/ui/skeleton';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { type CommercialOrder, commercialUserApi, formatCNY, formatUSD, microToUSD, type WalletDashboard } from '../api';
import { formatDate } from '../dates';
import { ChargesTab } from './charges-tab';
import { LedgerCard } from './ledger-card';
import { OrderPanel } from './order-panel';
import { OrdersTab } from './orders-tab';
import { DocsLink } from '../docs-link';
import { CopyIconButton, LoadError } from './parts';
import { invalidateBilling } from './payment';
import { PlansTab } from './plans-tab';
import { InvitesTab, RedeemCard } from './rewards';
import { TopupCard } from './topup-card';

const routeApi = getRouteApi('/_authenticated/billing/');

export default function BillingConsole() {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { apiBaseUrl } = usePublicBrand();
  const { order: returnedOrder } = routeApi.useSearch();
  const [trackedOrder, setTrackedOrder] = useState<string | null>(null);
  const [tab, setTab] = useState('topup');

  const wallet = useQuery({ queryKey: ['commercial', 'wallet'], queryFn: () => commercialUserApi.getWallet() });
  const channels = useQuery({ queryKey: ['commercial', 'payment-channels'], queryFn: () => commercialUserApi.listPaymentChannels() });
  const orderNo = trackedOrder ?? returnedOrder ?? null;
  const dash = wallet.data;

  const trackOrder = (order: CommercialOrder) => setTrackedOrder(order.order_no);
  const closeOrder = () => {
    setTrackedOrder(null);
    if (returnedOrder) void navigate({ to: '/billing', search: {}, replace: true });
  };
  const refresh = () => {
    invalidateBilling(queryClient);
    void channels.refetch();
  };
  const endpoint = `${apiBaseUrl}/v1`;

  return (
    <>
      <Header fixed />
      <Main>
        <div className='mb-6 flex flex-wrap items-center justify-between gap-3'>
          <div>
            <h1 className='text-2xl font-semibold tracking-tight'>{t('commercial.billing.title')}</h1>
            <p className='text-muted-foreground mt-0.5 text-sm'>{t('commercial.billing.subtitle')}</p>
          </div>
          <Button variant='outline' size='sm' className='gap-1.5' onClick={refresh}>
            <RefreshCw className='size-3.5' />
            {t('common.refresh')}
          </Button>
        </div>

        {dash && dash.wallet.balance_micro < 0 && (
          <Alert variant='destructive' className='mb-5' data-testid='wallet-debt'>
            <AlertTitle>{t('commercial.billing.debt.title', { amount: formatUSD(-dash.wallet.balance_micro, 4) })}</AlertTitle>
            <AlertDescription>{t('commercial.apiErrors.codes.wallet_in_debt')}</AlertDescription>
          </Alert>
        )}

        {wallet.isPending ? (
          <div className='mb-5 grid gap-4 md:grid-cols-3' aria-busy='true'>
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} className='h-32 w-full' />
            ))}
          </div>
        ) : !dash ? (
          <div className='mb-5'>
            <LoadError error={wallet.error} onRetry={wallet.refetch} />
          </div>
        ) : (
          <WalletSummary dash={dash} />
        )}

        <Card className='mb-6 py-4'>
          <CardContent className='flex flex-col justify-between gap-3 sm:flex-row sm:items-center'>
            <div className='min-w-0'>
              <div className='text-muted-foreground flex items-center gap-1.5 text-xs'>
                <Terminal className='size-3.5' />
                {t('commercial.billing.quickConnect.title')}
              </div>
              <div className='mt-1 flex min-w-0 items-center gap-1'>
                <code className='bg-secondary truncate rounded px-2 py-0.5 font-mono text-xs'>{endpoint}</code>
                <CopyIconButton text={endpoint} label={t('commercial.billing.copy')} />
              </div>
            </div>
            <div className='flex shrink-0 flex-wrap gap-2'>
              <Button size='sm' variant='outline' className='h-8 gap-1.5 text-xs' asChild>
                <Link to='/project/api-keys'>
                  <KeyRound className='size-3.5' />
                  {t('commercial.billing.quickConnect.manageKeys')}
                </Link>
              </Button>
              <Button size='sm' variant='ghost' className='h-8 gap-1.5 text-xs' asChild>
                <DocsLink>
                  <BookOpen className='size-3.5' />
                  {t('commercial.billing.quickConnect.viewDocs')}
                </DocsLink>
              </Button>
            </div>
          </CardContent>
        </Card>

        {orderNo && (
          <div className='mb-6'>
            <OrderPanel key={orderNo} orderNo={orderNo} channels={channels.data?.items} onClose={closeOrder} />
          </div>
        )}

        <Tabs value={tab} onValueChange={setTab} className='space-y-6'>
          <div className='-mx-1 overflow-x-auto px-1 pb-1'>
            <TabsList className='w-max'>
              <TabsTrigger value='topup'>{t('commercial.billing.tabs.wallet')}</TabsTrigger>
              <TabsTrigger value='plans'>{t('commercial.billing.tabs.plans')}</TabsTrigger>
              <TabsTrigger value='orders'>{t('commercial.billing.tabs.orders')}</TabsTrigger>
              <TabsTrigger value='charges'>{t('commercial.billing.tabs.charges')}</TabsTrigger>
              <TabsTrigger value='redeem'>{t('commercial.billing.tabs.redeem')}</TabsTrigger>
              <TabsTrigger value='invites'>{t('commercial.billing.tabs.invites')}</TabsTrigger>
            </TabsList>
          </div>

          <TabsContent value='topup' className='space-y-6'>
            <TopupCard channels={channels} cnyPerUsd={dash?.cny_per_usd} onOrder={trackOrder} />
            <LedgerCard />
          </TabsContent>
          <TabsContent value='plans'>
            <PlansTab dashboard={dash} channels={channels.data?.items ?? []} onOrder={trackOrder} />
          </TabsContent>
          <TabsContent value='orders'>
            <OrdersTab channels={channels.data?.items} onOpen={setTrackedOrder} />
          </TabsContent>
          <TabsContent value='charges'>
            <ChargesTab />
          </TabsContent>
          <TabsContent value='redeem'>
            <RedeemCard />
          </TabsContent>
          <TabsContent value='invites'>
            <InvitesTab />
          </TabsContent>
        </Tabs>
      </Main>
    </>
  );
}

function WalletSummary({ dash }: { dash: WalletDashboard }) {
  const { t, i18n } = useTranslation();
  const isZh = i18n.language?.toLowerCase().startsWith('zh') ?? false;
  const { wallet, subscription: sub } = dash;
  const dailyQuota = sub?.daily_quota_micro ?? 0;
  const periodQuota = sub ? sub.period_quota_micro || sub.monthly_quota_micro || 0 : 0;
  const pct = (used: number, quota: number) => (quota > 0 ? Math.min(100, Math.round((used / quota) * 100)) : 0);

  return (
    <div className='mb-5 grid gap-4 md:grid-cols-3' data-testid='wallet-summary'>
      <Card className='gap-2'>
        <CardHeader>
          <CardTitle className='text-muted-foreground text-xs font-medium'>{t('commercial.billing.cards.availableBalance')}</CardTitle>
        </CardHeader>
        <CardContent className='space-y-1'>
          <div className='font-mono text-2xl font-semibold tabular-nums' data-testid='wallet-available'>
            {formatUSD(wallet.available_micro, 4)}
          </div>
          {dash.cny_per_usd > 0 && (
            <p className='text-muted-foreground font-mono text-xs tabular-nums'>
              ≈ {formatCNY(Math.round(microToUSD(wallet.available_micro) * dash.cny_per_usd * 100))}
            </p>
          )}
          {wallet.inflight_micro > 0 && (
            <p className='text-muted-foreground text-xs'>
              {t('commercial.billing.cards.inflightReserved', { amount: formatUSD(wallet.inflight_micro, 4) })}
            </p>
          )}
        </CardContent>
      </Card>

      <Card className='gap-2'>
        <CardHeader>
          <CardTitle className='text-muted-foreground text-xs font-medium'>{t('commercial.billing.cards.totalRecharged')}</CardTitle>
        </CardHeader>
        <CardContent className='space-y-1'>
          <div className='font-mono text-2xl font-semibold tabular-nums'>{formatUSD(wallet.total_recharged_micro, 2)}</div>
          <p className='text-muted-foreground text-xs'>
            {t('commercial.billing.cards.totalConsumed')}: <span className='font-mono tabular-nums'>{formatUSD(wallet.total_consumed_micro, 4)}</span>
          </p>
          {wallet.total_bonus_micro > 0 && (
            <p className='text-muted-foreground text-xs'>
              {t('commercial.billing.cards.totalBonus')}: <span className='font-mono tabular-nums'>{formatUSD(wallet.total_bonus_micro, 2)}</span>
            </p>
          )}
        </CardContent>
      </Card>

      <Card className='gap-2'>
        <CardHeader>
          <CardTitle className='text-muted-foreground text-xs font-medium'>{t('commercial.billing.cards.activePlan')}</CardTitle>
        </CardHeader>
        <CardContent className='space-y-2'>
          <div className='truncate text-lg font-semibold tracking-tight'>
            {sub ? (isZh ? sub.plan_name_zh || sub.plan_name_en : sub.plan_name_en || sub.plan_name_zh) : t('commercial.billing.cards.noActivePlan')}
          </div>
          {sub ? (
            <>
              <p className='text-muted-foreground text-xs'>
                {t('commercial.billing.cards.planRemaining')}:{' '}
                <span className='font-mono tabular-nums'>{formatUSD(dash.subscription_remaining_micro, 2)}</span> ·{' '}
                {t('commercial.billing.cards.expiresAt', { date: formatDate(sub.expires_at, i18n.language) })}
              </p>
              {dailyQuota > 0 && (
                <QuotaBar label={t('commercial.billing.plans.dailyUsed')} used={sub.daily_used_micro} quota={dailyQuota} percent={pct(sub.daily_used_micro, dailyQuota)} />
              )}
              {periodQuota > 0 && (
                <QuotaBar label={t('commercial.billing.plans.periodUsed')} used={sub.period_used_micro} quota={periodQuota} percent={pct(sub.period_used_micro, periodQuota)} />
              )}
            </>
          ) : (
            <p className='text-muted-foreground text-xs'>{t('commercial.billing.cards.payAsYouGo')}</p>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

function QuotaBar({ label, used, quota, percent }: { label: string; used: number; quota: number; percent: number }) {
  return (
    <div className='space-y-1'>
      <div className='flex justify-between gap-2 text-xs'>
        <span className='text-muted-foreground'>{label}</span>
        <span className='font-mono tabular-nums'>
          {formatUSD(used, 2)} / {formatUSD(quota, 2)}
        </span>
      </div>
      <Progress value={percent} className='h-1.5' aria-label={label} />
    </div>
  );
}
