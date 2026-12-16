// 职责: 跟踪一张订单直到结束：退避轮询状态，展示网关给的支付方式（新标签页跳转、二维码、自动提交的表单、沙箱确认），并支持取消或核对订单。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/billing/payment.ts
//   frontend/src/features/commercial/qr-code.tsx
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   网关支付完成后回跳 /billing?order=<订单号>，页面据此重新挂载本组件继续查询。
//   只在 pending 时轮询；订单离开 pending（含过期后补付到账）就刷新钱包、流水与页头余额。
//   过期订单仍可能收到迟到的付款，所以 expired 也能“核对并关闭”，后端会先向网关核实再关单或入账。
import { useEffect, useRef } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { ExternalLink, RefreshCw, X } from 'lucide-react';
import { toast } from 'sonner';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Skeleton } from '@/components/ui/skeleton';
import { type CommercialOrder, commercialUserApi, formatUSD, type PaymentChannelInfo } from '../api';
import { formatDateTime } from '../dates';
import { apiErrorInfo, errorMessage } from '../errors';
import { QrCode } from '../qr-code';
import { LoadError, OrderStatusBadge } from './parts';
import { channelLabel, invalidateBilling, orderPollDelay, orderQueryKey, payableText, safeHttpUrl, submitPaymentForm } from './payment';

export function OrderPanel({
  orderNo,
  channels,
  onClose,
}: {
  orderNo: string;
  channels: PaymentChannelInfo[] | undefined;
  onClose: () => void;
}) {
  const { t, i18n } = useTranslation();
  const isZh = i18n.language?.toLowerCase().startsWith('zh') ?? false;
  const queryClient = useQueryClient();
  const cardRef = useRef<HTMLDivElement>(null);
  const query = useQuery({
    queryKey: orderQueryKey(orderNo),
    queryFn: () => commercialUserApi.getOrder(orderNo),
    retry: 1,
    refetchInterval: (q) => {
      const order = q.state.data;
      if (!order || order.status !== 'pending') return false;
      // ponytail: gives up 5 min after expiry; the backend's expiry job flips the status well before that.
      if (Date.parse(order.expires_at) + 5 * 60_000 < Date.now()) return false;
      return orderPollDelay(q.state.dataUpdateCount);
    },
  });
  const order = query.data;
  const status = order?.status;

  useEffect(() => {
    cardRef.current?.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  }, [orderNo]);

  useEffect(() => {
    if (status && status !== 'pending') invalidateBilling(queryClient);
  }, [status, queryClient]);

  const sandboxPay = useMutation({
    mutationFn: () => commercialUserApi.sandboxPayOrder(orderNo),
    onSuccess: (res) => queryClient.setQueryData(orderQueryKey(orderNo), res.order),
    onError: (err) => {
      void query.refetch();
      toast.error(errorMessage(t, err));
    },
  });

  const cancel = useMutation({
    mutationFn: () => commercialUserApi.cancelOrder(orderNo),
    onSuccess: (res) => {
      queryClient.setQueryData(orderQueryKey(orderNo), res.order);
      toast.success(t(`commercial.billing.order.cancelResult.${res.result}`));
    },
    onError: (err) => {
      void query.refetch();
      toast.error(apiErrorInfo(err).status === 409 ? t('commercial.billing.order.cancelConflict') : errorMessage(t, err));
    },
  });

  const openPayment = () => {
    const payment = order?.payment;
    if (payment?.type === 'redirect') {
      const url = safeHttpUrl(payment.url);
      if (url) {
        window.open(url, '_blank', 'noopener,noreferrer');
        return;
      }
    } else if (payment?.type === 'form' && submitPaymentForm(payment)) {
      return;
    }
    toast.error(t('commercial.billing.order.badPaymentLink'));
  };

  return (
    <Card ref={cardRef} className='scroll-mt-20' data-testid='order-panel'>
      <CardHeader className='flex flex-row items-start justify-between gap-3'>
        <div className='min-w-0 space-y-1'>
          <CardTitle className='text-base'>
            {t(order?.order_type === 'plan' ? 'commercial.billing.order.planTitle' : 'commercial.billing.order.topupTitle')}
          </CardTitle>
          <CardDescription className='font-mono text-xs break-all'>{orderNo}</CardDescription>
        </div>
        <div className='flex shrink-0 items-center gap-2'>
          {order && <OrderStatusBadge status={order.status} />}
          <Button variant='ghost' size='icon' className='size-7' aria-label={t('common.buttons.close')} onClick={onClose}>
            <X className='size-4' />
          </Button>
        </div>
      </CardHeader>
      <CardContent className='space-y-4 text-sm'>
        {query.isPending ? (
          <div className='space-y-2' aria-busy='true'>
            <Skeleton className='h-5 w-1/2' />
            <Skeleton className='h-24 w-full' />
          </div>
        ) : !order ? (
          <LoadError error={query.error} onRetry={query.refetch} />
        ) : (
          <>
            <dl className='grid gap-x-6 gap-y-2 sm:grid-cols-3'>
              <div>
                <dt className='text-muted-foreground text-xs'>{t('commercial.billing.orders.amount')}</dt>
                <dd className='font-mono font-medium tabular-nums'>{formatUSD(order.amount_micro, 2)}</dd>
              </div>
              <div>
                <dt className='text-muted-foreground text-xs'>{t('commercial.billing.orders.payable')}</dt>
                <dd className='font-mono font-medium tabular-nums'>{payableText(order)}</dd>
              </div>
              <div>
                <dt className='text-muted-foreground text-xs'>{t('commercial.billing.orders.provider')}</dt>
                <dd>{channelLabel(order, channels, isZh)}</dd>
              </div>
            </dl>

            {order.status === 'pending' && (
              <div className='space-y-3'>
                {order.provider === 'sandbox' ? (
                  <div className='flex flex-wrap items-center gap-3'>
                    <Button size='sm' disabled={sandboxPay.isPending} onClick={() => sandboxPay.mutate()} data-testid='order-sandbox-pay'>
                      {t('commercial.billing.topup.sandboxConfirm')}
                    </Button>
                    <span className='text-muted-foreground text-xs'>{t('commercial.billing.order.sandboxHint')}</span>
                  </div>
                ) : order.payment?.type === 'qrcode' ? (
                  <div className='flex flex-col items-start gap-3 sm:flex-row sm:items-center'>
                    <QrCode value={order.payment.qr_code} label={t('commercial.billing.order.qrLabel')} className='border-border w-44 border' />
                    <p className='text-muted-foreground max-w-sm text-sm'>
                      {t(
                        order.pay_channel === 'wxpay'
                          ? 'commercial.billing.order.scanWechat'
                          : order.pay_channel === 'alipay'
                            ? 'commercial.billing.order.scanAlipay'
                            : 'commercial.billing.order.scanGeneric',
                        { amount: payableText(order) }
                      )}
                    </p>
                  </div>
                ) : order.payment ? (
                  <div className='flex flex-wrap items-center gap-3'>
                    <Button size='sm' className='gap-1.5' onClick={openPayment} data-testid='order-open-payment'>
                      {t('commercial.billing.topup.openPayUrl')}
                      <ExternalLink className='size-3.5' />
                    </Button>
                    <span className='text-muted-foreground text-xs'>{t('commercial.billing.order.newTabHint')}</span>
                  </div>
                ) : (
                  <p className='text-muted-foreground'>{t('commercial.billing.order.noPayment')}</p>
                )}
                <p className='text-muted-foreground text-xs'>
                  {t('commercial.billing.order.payBefore', { time: formatDateTime(order.expires_at, i18n.language) })}{' '}
                  {t('commercial.billing.order.autoRefresh')}
                </p>
              </div>
            )}

            {order.status !== 'pending' && <OrderOutcome order={order} />}

            <div className='flex flex-wrap gap-2'>
              {order.status === 'pending' && (
                <Button size='sm' variant='outline' className='gap-1.5' disabled={query.isFetching} onClick={() => query.refetch()}>
                  <RefreshCw className='size-3.5' />
                  {t('commercial.billing.order.checkNow')}
                </Button>
              )}
              {(order.status === 'pending' || order.status === 'expired') && (
                <Button size='sm' variant='ghost' disabled={cancel.isPending} onClick={() => cancel.mutate()} data-testid='order-cancel'>
                  {t(order.status === 'pending' ? 'commercial.billing.order.cancel' : 'commercial.billing.order.verifyAndClose')}
                </Button>
              )}
            </div>
          </>
        )}
      </CardContent>
    </Card>
  );
}

function OrderOutcome({ order }: { order: CommercialOrder }) {
  const { t } = useTranslation();
  const amount = formatUSD(order.amount_micro, 2);
  const refunded = formatUSD(order.refunded_micro, 2);
  const message =
    order.status === 'paid'
      ? t(order.order_type === 'plan' ? 'commercial.billing.order.paidPlan' : 'commercial.billing.order.paidTopup', { amount })
      : order.status === 'refunded' || order.status === 'partially_refunded'
        ? t(`commercial.billing.order.${order.status === 'refunded' ? 'refunded' : 'partiallyRefunded'}`, { amount: refunded })
        : t(`commercial.billing.order.${order.status}`);
  return (
    <Alert variant={order.status === 'failed' ? 'destructive' : 'default'}>
      <AlertDescription>{message}</AlertDescription>
    </Alert>
  );
}
