// 职责: 充值表单：选择金额与支付方式下单，下单成功后交给订单面板展示支付方式并跟踪到账。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/features/commercial/errors.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   人民币金额按管理员设置的汇率估算，实付以订单为准；不要写成“实时汇率”。
//   新账户单笔上限（400 topup_limit_new_account）要带出上限金额和解除时间。
import { useState } from 'react';
import { type UseQueryResult, useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Skeleton } from '@/components/ui/skeleton';
import { type CommercialOrder, commercialUserApi, formatCNY, formatUSD, MICRO_USD_PER_USD, type PaymentChannelInfo } from '../api';
import { formatDateTime } from '../dates';
import { apiErrorInfo, errorMessage } from '../errors';
import { LoadError } from './parts';
import { channelKey } from './payment';

const PRESET_AMOUNTS = [5, 10, 20, 50, 100];
const MIN_TOPUP_USD = 0.5;
const MAX_TOPUP_USD = 100_000;

export function TopupCard({
  channels,
  cnyPerUsd,
  onOrder,
}: {
  channels: UseQueryResult<{ items: PaymentChannelInfo[] }>;
  cnyPerUsd: number | undefined;
  onOrder: (order: CommercialOrder) => void;
}) {
  const { t, i18n } = useTranslation();
  const isZh = i18n.language?.toLowerCase().startsWith('zh') ?? false;
  const queryClient = useQueryClient();
  const [amount, setAmount] = useState('10');
  const [picked, setPicked] = useState('');
  const [error, setError] = useState('');

  const items = channels.data?.items ?? [];
  const selected = items.find((c) => channelKey(c) === picked) ?? items[0];
  const usd = Number(amount);
  const amountValid = amount.trim() !== '' && Number.isFinite(usd) && usd >= MIN_TOPUP_USD && usd <= MAX_TOPUP_USD;

  const create = useMutation({
    mutationFn: (channel: PaymentChannelInfo) =>
      commercialUserApi.createOrder({ order_type: 'topup', amount_usd: usd, provider: channel.provider, pay_channel: channel.pay_channel }),
    onSuccess: (order) => {
      setError('');
      void queryClient.invalidateQueries({ queryKey: ['commercial', 'my-orders'] });
      onOrder(order);
    },
    onError: (err) => {
      const info = apiErrorInfo(err);
      if (info.code === 'topup_limit_new_account') {
        setError(
          t('commercial.billing.topup.newAccountLimit', {
            max: formatUSD(Number(info.body.max_amount_micro) || 0, 2),
            time: formatDateTime(String(info.body.limit_lifts_at ?? ''), i18n.language),
          })
        );
      } else {
        setError(info.status === 503 ? t('commercial.billing.topup.channelUnavailable') : errorMessage(t, err));
      }
    },
  });

  const estimate = !amountValid || !selected
    ? ''
    : selected.currency === 'USD'
      ? formatUSD(usd * MICRO_USD_PER_USD, 2)
      : cnyPerUsd
        ? `≈ ${formatCNY(Math.round(usd * cnyPerUsd * 100))}`
        : '';

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('commercial.billing.topup.title')}</CardTitle>
        <CardDescription>{t('commercial.billing.topup.subtitle')}</CardDescription>
      </CardHeader>
      <CardContent className='space-y-5'>
        <div className='grid gap-5 md:grid-cols-2'>
          <div className='space-y-2'>
            <Label htmlFor='topup-amount'>{t('commercial.billing.topup.amountLabel')}</Label>
            <div className='flex flex-wrap gap-2'>
              {PRESET_AMOUNTS.map((v) => (
                <Button key={v} type='button' size='sm' variant={amount === String(v) ? 'default' : 'outline'} onClick={() => setAmount(String(v))}>
                  ${v}
                </Button>
              ))}
            </div>
            <Input
              id='topup-amount'
              type='number'
              inputMode='decimal'
              min={MIN_TOPUP_USD}
              max={MAX_TOPUP_USD}
              step='0.01'
              value={amount}
              aria-invalid={!amountValid}
              onChange={(e) => setAmount(e.target.value)}
              data-testid='topup-amount'
            />
            <p className={amountValid ? 'text-muted-foreground text-xs' : 'text-destructive text-xs'}>
              {t('commercial.billing.topup.amountRange', { min: '$0.50', max: '$100,000' })}
            </p>
          </div>

          <div className='space-y-2'>
            <Label>{t('commercial.billing.topup.channelLabel')}</Label>
            {channels.isPending ? (
              <Skeleton className='h-9 w-full' />
            ) : channels.isError ? (
              <LoadError error={channels.error} onRetry={channels.refetch} />
            ) : items.length === 0 ? (
              <p className='text-muted-foreground rounded-md border border-dashed p-3 text-xs' data-testid='topup-no-channels'>
                {t('commercial.billing.topup.noChannels')}
              </p>
            ) : (
              <div className='flex flex-wrap gap-2' role='radiogroup' aria-label={t('commercial.billing.topup.channelLabel')}>
                {items.map((c) => (
                  <Button
                    key={channelKey(c)}
                    type='button'
                    size='sm'
                    role='radio'
                    aria-checked={selected === c}
                    variant={selected === c ? 'default' : 'outline'}
                    onClick={() => setPicked(channelKey(c))}
                  >
                    {isZh ? c.label_zh : c.label_en}
                  </Button>
                ))}
              </div>
            )}
            {estimate && (
              <p className='text-muted-foreground text-xs'>
                {t('commercial.billing.topup.estimatedPay')}: <span className='text-foreground font-mono font-medium'>{estimate}</span>
                {selected?.currency !== 'USD' && cnyPerUsd ? ` · ${t('commercial.billing.topup.rateNote', { rate: cnyPerUsd })}` : ''}
              </p>
            )}
          </div>
        </div>

        {error && (
          <p role='alert' className='text-destructive text-sm' data-testid='topup-error'>
            {error}
          </p>
        )}

        <Button
          disabled={!selected || !amountValid || create.isPending}
          onClick={() => selected && create.mutate(selected)}
          data-testid='topup-submit'
        >
          {create.isPending ? t('commercial.billing.topup.creating') : t('commercial.billing.topup.submit')}
        </Button>
      </CardContent>
    </Card>
  );
}
