// 职责: 套餐列表与购买确认：按 can_renew / switch_blocked_until 区分购买、续费与暂不可买，确认框里选钱包余额或在线支付。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/features/commercial/billing/payment.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   持有其他有效套餐时后端拒绝购买（409 plan_switch_blocked），不会替换旧套餐；文案要说清当前套餐与到期时间。
//   套餐按 period_days 天计，不是自然月。钱包余额不足时后端回 402 且没有 code。
//   套餐被停用或删除后，钱包购买和下单付款都回 404 plan_unavailable：提示套餐已下架并刷新列表。
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Label } from '@/components/ui/label';
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group';
import { Skeleton } from '@/components/ui/skeleton';
import { ConfirmDialog } from '@/components/confirm-dialog';
import {
  type CommercialOrder,
  commercialUserApi,
  formatUSD,
  type PaymentChannelInfo,
  type PurchasablePlan,
  type WalletDashboard,
} from '../api';
import { formatDate } from '../dates';
import { apiErrorInfo, errorMessage } from '../errors';
import { LoadError } from './parts';
import { channelKey, invalidateBilling } from './payment';

const pickName = (isZh: boolean, zh?: string, en?: string) => (isZh ? zh || en : en || zh) ?? '';

export function PlansTab({
  dashboard,
  channels,
  onOrder,
}: {
  dashboard: WalletDashboard | undefined;
  channels: PaymentChannelInfo[];
  onOrder: (order: CommercialOrder) => void;
}) {
  const { t, i18n } = useTranslation();
  const isZh = i18n.language?.toLowerCase().startsWith('zh') ?? false;
  const plans = useQuery({ queryKey: ['commercial', 'plans'], queryFn: () => commercialUserApi.listPlans() });
  const [buying, setBuying] = useState<PurchasablePlan | null>(null);
  const items = plans.data?.items ?? [];

  if (plans.isPending) {
    return (
      <div className='grid gap-5 md:grid-cols-3' aria-busy='true'>
        {[0, 1, 2].map((i) => (
          <Skeleton key={i} className='h-64 w-full' />
        ))}
      </div>
    );
  }
  if (plans.isError) return <LoadError error={plans.error} onRetry={plans.refetch} />;
  if (items.length === 0) {
    return <p className='text-muted-foreground rounded-lg border border-dashed p-8 text-center text-sm'>{t('commercial.billing.plans.empty')}</p>;
  }

  return (
    <>
      <div className='grid gap-5 md:grid-cols-2 xl:grid-cols-3'>
        {items.map((plan) => {
          const quota = plan.period_quota_micro || plan.monthly_quota_micro;
          return (
            <Card key={plan.id} data-testid='plan-card'>
              <CardHeader>
                <div className='flex items-start justify-between gap-2'>
                  <CardTitle>{pickName(isZh, plan.name_zh, plan.name_en)}</CardTitle>
                  {plan.can_renew && <Badge variant='secondary'>{t('commercial.billing.plans.current')}</Badge>}
                </div>
                {pickName(isZh, plan.desc_zh, plan.desc_en) && <CardDescription>{pickName(isZh, plan.desc_zh, plan.desc_en)}</CardDescription>}
                <div className='pt-2'>
                  <span className='font-mono text-2xl font-semibold tabular-nums'>{formatUSD(plan.price_micro, 2)}</span>
                  <span className='text-muted-foreground ml-1 text-xs'>{t('commercial.billing.plans.perDays', { days: plan.period_days })}</span>
                </div>
              </CardHeader>
              <CardContent className='flex flex-1 flex-col gap-4'>
                <dl className='space-y-1.5 text-sm'>
                  <div className='flex justify-between gap-3'>
                    <dt className='text-muted-foreground'>{t('commercial.billing.plans.dailyQuota')}</dt>
                    <dd className='font-mono tabular-nums'>
                      {plan.daily_quota_micro > 0 ? formatUSD(plan.daily_quota_micro, 2) : t('commercial.billing.plans.noLimit')}
                    </dd>
                  </div>
                  <div className='flex justify-between gap-3'>
                    <dt className='text-muted-foreground'>{t('commercial.billing.plans.periodQuota', { days: plan.period_days })}</dt>
                    <dd className='font-mono tabular-nums'>{quota > 0 ? formatUSD(quota, 2) : t('commercial.billing.plans.noLimit')}</dd>
                  </div>
                  <div className='flex justify-between gap-3'>
                    <dt className='text-muted-foreground shrink-0'>{t('commercial.billing.plans.models')}</dt>
                    <dd className='min-w-0 text-right break-words'>
                      {plan.allowed_models?.length ? plan.allowed_models.join(', ') : t('commercial.billing.plans.allModels')}
                    </dd>
                  </div>
                </dl>
                <p className='text-muted-foreground mt-auto text-xs'>
                  {plan.switch_blocked_until
                    ? t('commercial.billing.plans.blockedUntil', { date: formatDate(plan.switch_blocked_until, i18n.language) })
                    : plan.can_renew
                      ? t('commercial.billing.plans.renewUntil', { date: formatDate(plan.renew_expires_at, i18n.language) })
                      : t('commercial.billing.plans.startsNow', { days: plan.period_days })}
                </p>
                <Button className='w-full' disabled={Boolean(plan.switch_blocked_until)} onClick={() => setBuying(plan)} data-testid='plan-buy'>
                  {plan.switch_blocked_until
                    ? t('commercial.billing.plans.unavailableNow')
                    : plan.can_renew
                      ? t('commercial.billing.plans.renew')
                      : t('commercial.billing.plans.buy')}
                </Button>
              </CardContent>
            </Card>
          );
        })}
      </div>
      {buying && (
        <PlanDialog
          key={buying.id}
          plan={buying}
          dashboard={dashboard}
          channels={channels}
          onClose={() => setBuying(null)}
          onOrder={(order) => {
            setBuying(null);
            onOrder(order);
          }}
        />
      )}
    </>
  );
}

function PlanDialog({
  plan,
  dashboard,
  channels,
  onClose,
  onOrder,
}: {
  plan: PurchasablePlan;
  dashboard: WalletDashboard | undefined;
  channels: PaymentChannelInfo[];
  onClose: () => void;
  onOrder: (order: CommercialOrder) => void;
}) {
  const { t, i18n } = useTranslation();
  const isZh = i18n.language?.toLowerCase().startsWith('zh') ?? false;
  const queryClient = useQueryClient();
  const available = dashboard?.wallet.available_micro;
  const walletEnough = available !== undefined && available >= plan.price_micro;
  const [picked, setPicked] = useState('');
  const [error, setError] = useState('');
  const method = picked || (walletEnough ? 'wallet' : channels[0] ? channelKey(channels[0]) : '');
  const quota = plan.period_quota_micro || plan.monthly_quota_micro;

  const onError = (err: unknown) => {
    const info = apiErrorInfo(err);
    if (info.code === 'plan_switch_blocked') {
      const current = (info.body.current_plan ?? {}) as { name_zh?: string; name_en?: string };
      setError(
        t('commercial.billing.plans.switchBlocked', {
          plan: pickName(isZh, current.name_zh, current.name_en),
          date: formatDate(String(info.body.expires_at ?? ''), i18n.language),
        })
      );
    } else if (info.status === 402 && !info.code) {
      setError(t('commercial.billing.plans.insufficient'));
    } else if (info.status === 404) {
      setError(t('commercial.billing.plans.gone'));
    } else {
      setError(errorMessage(t, err));
    }
    if (info.status === 409 || info.status === 404) void queryClient.invalidateQueries({ queryKey: ['commercial', 'plans'] });
  };

  const subscribe = useMutation({
    mutationFn: () => commercialUserApi.subscribePlan(plan.id),
    onSuccess: ({ subscription }) => {
      invalidateBilling(queryClient);
      const date = formatDate(subscription.expires_at, i18n.language);
      toast.success(t(subscription.renewed ? 'commercial.billing.plans.renewed' : 'commercial.billing.plans.subscribed', { date }));
      onClose();
    },
    onError,
  });

  const order = useMutation({
    mutationFn: (channel: PaymentChannelInfo) =>
      commercialUserApi.createOrder({ order_type: 'plan', plan_id: plan.id, provider: channel.provider, pay_channel: channel.pay_channel }),
    onSuccess: (created) => {
      void queryClient.invalidateQueries({ queryKey: ['commercial', 'my-orders'] });
      onOrder(created);
    },
    onError,
  });

  const confirm = () => {
    setError('');
    if (method === 'wallet') {
      subscribe.mutate();
      return;
    }
    const channel = channels.find((c) => channelKey(c) === method);
    if (channel) order.mutate(channel);
  };

  return (
    <ConfirmDialog
      open
      onOpenChange={(open) => !open && onClose()}
      title={t(plan.can_renew ? 'commercial.billing.plans.confirmRenewTitle' : 'commercial.billing.plans.confirmTitle')}
      desc={
        <dl className='text-foreground mt-2 space-y-1.5 text-sm'>
          <div className='flex justify-between gap-3'>
            <dt className='text-muted-foreground'>{t('commercial.billing.plans.plan')}</dt>
            <dd className='font-medium'>{pickName(isZh, plan.name_zh, plan.name_en)}</dd>
          </div>
          <div className='flex justify-between gap-3'>
            <dt className='text-muted-foreground'>{t('commercial.billing.plans.price')}</dt>
            <dd className='font-mono tabular-nums'>{formatUSD(plan.price_micro, 2)}</dd>
          </div>
          <div className='flex justify-between gap-3'>
            <dt className='text-muted-foreground'>{t('commercial.billing.plans.period')}</dt>
            <dd>{t('commercial.billing.plans.days', { days: plan.period_days })}</dd>
          </div>
          <div className='flex justify-between gap-3'>
            <dt className='text-muted-foreground'>{t('commercial.billing.plans.dailyQuota')}</dt>
            <dd className='font-mono tabular-nums'>
              {plan.daily_quota_micro > 0 ? formatUSD(plan.daily_quota_micro, 2) : t('commercial.billing.plans.noLimit')}
            </dd>
          </div>
          <div className='flex justify-between gap-3'>
            <dt className='text-muted-foreground'>{t('commercial.billing.plans.periodQuota', { days: plan.period_days })}</dt>
            <dd className='font-mono tabular-nums'>{quota > 0 ? formatUSD(quota, 2) : t('commercial.billing.plans.noLimit')}</dd>
          </div>
          <p className='text-muted-foreground pt-1 text-xs'>
            {plan.can_renew
              ? t('commercial.billing.plans.renewUntil', { date: formatDate(plan.renew_expires_at, i18n.language) })
              : t('commercial.billing.plans.startsNow', { days: plan.period_days })}
          </p>
        </dl>
      }
      cancelBtnText={t('common.buttons.cancel')}
      confirmText={t(method === 'wallet' ? 'commercial.billing.plans.payFromWallet' : 'commercial.billing.plans.payOnline')}
      disabled={!method}
      isLoading={subscribe.isPending || order.isPending}
      handleConfirm={confirm}
    >
      <div className='space-y-2'>
        <p className='text-sm font-medium'>{t('commercial.billing.plans.payWith')}</p>
        <RadioGroup value={method} onValueChange={setPicked} className='gap-2'>
          <Label className='border-border flex items-center gap-3 rounded-md border px-3 py-2 font-normal has-disabled:opacity-60'>
            <RadioGroupItem value='wallet' disabled={!walletEnough} />
            <span className='flex-1'>{t('commercial.billing.plans.walletOption')}</span>
            <span className='text-muted-foreground font-mono text-xs tabular-nums'>
              {available === undefined
                ? '—'
                : walletEnough
                  ? formatUSD(available, 2)
                  : t('commercial.billing.plans.walletShort', { amount: formatUSD(available, 2) })}
            </span>
          </Label>
          {channels.map((c) => (
            <Label key={channelKey(c)} className='border-border flex items-center gap-3 rounded-md border px-3 py-2 font-normal'>
              <RadioGroupItem value={channelKey(c)} />
              <span className='flex-1'>{isZh ? c.label_zh : c.label_en}</span>
            </Label>
          ))}
        </RadioGroup>
        {error && (
          <p role='alert' className='text-destructive text-sm' data-testid='plan-error'>
            {error}
          </p>
        )}
      </div>
    </ConfirmDialog>
  );
}
