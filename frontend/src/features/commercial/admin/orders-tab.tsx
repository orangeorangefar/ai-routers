// 职责: 全站订单列表：按状态筛选、分页、导出当前页 CSV，点订单号打开详情（同步、取消、人工标记已付、退款与支付事件）。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/order-detail-dialog.tsx
//   frontend/src/features/commercial/csv.ts
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
import { useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { Download } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { formatCNY, formatUSD, microToUSD } from '../api';
import { downloadSafeCsv } from '../csv';
import { adminApi, type AdminOrder } from './admin-api';
import { formatTime } from './hooks';
import { OrderDetailDialog } from './order-detail-dialog';
import { PAGE_SIZE, Pager, QueryRows, StatusBadge } from './shared';

const STATUSES = ['pending', 'paid', 'expired', 'cancelled', 'failed', 'partially_refunded', 'refunded'];
const ALL = 'all';

export function OrdersTab() {
  const { t } = useTranslation();
  const [status, setStatus] = useState(ALL);
  const [page, setPage] = useState(0);
  const [openOrder, setOpenOrder] = useState<AdminOrder | null>(null);

  const orders = useQuery({
    queryKey: ['commercial-admin', 'orders', status, page],
    queryFn: () => adminApi.listOrders(status === ALL ? '' : status, PAGE_SIZE, page * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const items = orders.data?.items ?? [];

  const exportCsv = () =>
    downloadSafeCsv(
      `ai-routers-orders-${new Date().toISOString().slice(0, 10)}.csv`,
      ['OrderNo', 'User', 'Type', 'Provider', 'Channel', 'CreditUSD', 'RefundedUSD', 'Currency', 'PayableCNYCents', 'Status', 'CreatedAt'],
      items.map((o) => [
        o.order_no,
        o.user_email || `#${o.user_id}`,
        o.order_type,
        o.provider,
        o.pay_channel,
        microToUSD(o.amount_micro).toFixed(2),
        microToUSD(o.refunded_micro).toFixed(2),
        o.currency,
        o.pay_amount_cny_cents,
        o.status,
        o.created_at,
      ])
    );

  return (
    <Card>
      <CardHeader className='flex flex-wrap items-center justify-between gap-3'>
        <CardTitle>{t('commercialAdmin.tabs.orders')}</CardTitle>
        <div className='flex flex-wrap items-center gap-2'>
          <Select
            value={status}
            onValueChange={(v) => {
              setStatus(v);
              setPage(0);
            }}
          >
            <SelectTrigger size='sm' className='w-40' aria-label={t('commercialAdmin.orders.statusFilter')}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL}>{t('commercialAdmin.orders.allStatuses')}</SelectItem>
              {STATUSES.map((s) => (
                <SelectItem key={s} value={s}>
                  {t(`commercialAdmin.status.${s}`)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Button size='sm' variant='outline' className='gap-1.5' disabled={items.length === 0} onClick={exportCsv}>
            <Download className='size-3.5' />
            {t('commercialAdmin.orders.exportPage')}
          </Button>
        </div>
      </CardHeader>
      <CardContent>
        <div className='overflow-x-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('commercialAdmin.orders.orderNo')}</TableHead>
                <TableHead>{t('commercialAdmin.common.user')}</TableHead>
                <TableHead>{t('commercialAdmin.orders.type')}</TableHead>
                <TableHead>{t('commercialAdmin.orders.provider')}</TableHead>
                <TableHead>{t('commercialAdmin.orders.amount')}</TableHead>
                <TableHead>{t('commercialAdmin.orders.payable')}</TableHead>
                <TableHead>{t('commercialAdmin.orders.refunded')}</TableHead>
                <TableHead>{t('commercialAdmin.common.status')}</TableHead>
                <TableHead>{t('commercialAdmin.common.createdAt')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              <QueryRows query={orders} colSpan={9} count={items.length} empty={t('commercialAdmin.orders.empty')}>
                {items.map((o) => (
                  <TableRow key={o.id}>
                    <TableCell>
                      <Button variant='link' className='h-auto p-0 font-mono text-xs' onClick={() => setOpenOrder(o)}>
                        {o.order_no}
                      </Button>
                    </TableCell>
                    <TableCell className='text-xs'>{o.user_email || `#${o.user_id}`}</TableCell>
                    <TableCell className='text-xs'>{t(`commercialAdmin.orders.types.${o.order_type}`, { defaultValue: o.order_type })}</TableCell>
                    <TableCell className='text-xs uppercase'>
                      {o.provider}{o.pay_channel && ` / ${o.pay_channel}`}
                    </TableCell>
                    <TableCell className='font-mono text-xs'>{formatUSD(o.amount_micro, 2)}</TableCell>
                    <TableCell className='font-mono text-xs'>
                      {o.currency === 'USD' ? formatUSD(o.amount_micro, 2) : formatCNY(o.pay_amount_cny_cents)}
                    </TableCell>
                    <TableCell className='font-mono text-xs'>{o.refunded_micro ? formatUSD(o.refunded_micro, 2) : '-'}</TableCell>
                    <TableCell>
                      <StatusBadge status={o.status} />
                    </TableCell>
                    <TableCell className='text-muted-foreground font-mono text-xs'>{formatTime(o.created_at)}</TableCell>
                  </TableRow>
                ))}
              </QueryRows>
            </TableBody>
          </Table>
        </div>
        <Pager page={page} total={orders.data?.total ?? 0} onPage={setPage} />
      </CardContent>
      <OrderDetailDialog order={openOrder} onClose={() => setOpenOrder(null)} />
    </Card>
  );
}
