// 职责: 我的订单列表：状态（含退款金额）、应付金额与支付方式，点开交给订单面板继续支付、核对或查看。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/billing/order-panel.tsx
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
import { useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { commercialUserApi, formatUSD, type PaymentChannelInfo } from '../api';
import { formatDateTime } from '../dates';
import { OrderStatusBadge, Pager, StatusRow } from './parts';
import { channelLabel, payableText } from './payment';

const PAGE_SIZE = 20;

export function OrdersTab({ channels, onOpen }: { channels: PaymentChannelInfo[] | undefined; onOpen: (orderNo: string) => void }) {
  const { t, i18n } = useTranslation();
  const isZh = i18n.language?.toLowerCase().startsWith('zh') ?? false;
  const [page, setPage] = useState(0);
  const query = useQuery({
    queryKey: ['commercial', 'my-orders', page],
    queryFn: () => commercialUserApi.listOrders(PAGE_SIZE, page * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const items = query.data?.items ?? [];

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('commercial.billing.orders.title')}</CardTitle>
      </CardHeader>
      <CardContent>
        <div className='overflow-x-auto rounded-md border'>
          <table className='w-full min-w-[760px] text-left text-sm'>
            <thead className='bg-muted/50 border-b text-xs'>
              <tr>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.orders.orderNo')}</th>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.orders.type')}</th>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.orders.provider')}</th>
                <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.orders.amount')}</th>
                <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.orders.payable')}</th>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.orders.status')}</th>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.orders.createdAt')}</th>
                <th className='px-3 py-2.5 font-medium'>
                  <span className='sr-only'>{t('commercial.billing.orders.action')}</span>
                </th>
              </tr>
            </thead>
            <tbody className='divide-y'>
              <StatusRow query={query} colSpan={8} isEmpty={!items.length} emptyText={t('commercial.billing.orders.empty')} />
              {items.map((order) => (
                <tr key={order.id} data-testid='order-row'>
                  <td className='px-3 py-2.5 font-mono text-xs'>{order.order_no}</td>
                  <td className='px-3 py-2.5 text-xs whitespace-nowrap'>{t(`commercial.billing.orders.types.${order.order_type}`)}</td>
                  <td className='px-3 py-2.5 text-xs whitespace-nowrap'>{channelLabel(order, channels, isZh)}</td>
                  <td className='px-3 py-2.5 text-right font-mono text-xs tabular-nums'>{formatUSD(order.amount_micro, 2)}</td>
                  <td className='px-3 py-2.5 text-right font-mono text-xs tabular-nums'>{payableText(order)}</td>
                  <td className='px-3 py-2.5'>
                    <div className='flex flex-col items-start gap-1'>
                      <OrderStatusBadge status={order.status} />
                      {order.refunded_micro > 0 && (
                        <span className='text-muted-foreground text-[11px] whitespace-nowrap'>
                          {t('commercial.billing.orders.refundedAmount', { amount: formatUSD(order.refunded_micro, 2) })}
                        </span>
                      )}
                    </div>
                  </td>
                  <td className='text-muted-foreground px-3 py-2.5 text-xs whitespace-nowrap'>{formatDateTime(order.created_at, i18n.language)}</td>
                  <td className='px-3 py-2.5 text-right'>
                    <Button size='sm' variant={order.status === 'pending' ? 'default' : 'ghost'} className='h-7 text-xs' onClick={() => onOpen(order.order_no)}>
                      {t(
                        order.status === 'pending'
                          ? 'commercial.billing.orders.continuePay'
                          : order.status === 'expired'
                            ? 'commercial.billing.orders.verify'
                            : 'commercial.billing.orders.details'
                      )}
                    </Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <Pager page={page} pageSize={PAGE_SIZE} total={query.data?.total ?? 0} onPage={setPage} />
      </CardContent>
    </Card>
  );
}
