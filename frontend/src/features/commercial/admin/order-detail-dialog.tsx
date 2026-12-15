// 职责: 订单详情对话框：订单字段、同步网关状态、取消、人工标记已付（二次确认）、退款入口、退款记录的同步与人工处理、支付事件。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/refund-dialog.tsx
//   internal/commercial/service_order_close.go
//   internal/commercial/handlers_orders.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   取消先在网关关单；易支付和从未打开过收银台的支付宝订单关不掉，之后仍可能付款入账，确认框要说明。
//   沙箱订单不能同步或人工标记已付（后端返回 400），按钮直接不显示。
import { Fragment, useState, type ReactNode } from 'react';
import { keepPreviousData, useMutation, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group';
import { Separator } from '@/components/ui/separator';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Textarea } from '@/components/ui/textarea';
import { formatCNY, formatUSD } from '../api';
import { CopyIconButton } from '../billing/parts';
import { adminApi, type AdminOrder, type OrderActionResult, type Refund } from './admin-api';
import { formatTime, useAdminErrors, useRefreshAdmin } from './hooks';
import { RefundDialog } from './refund-dialog';
import { FormField, JsonBlock, PAGE_SIZE, Pager, QueryRows, StatusBadge } from './shared';
import { refundableMicro } from './utils';

const CANCELLABLE = ['pending', 'expired'];
const MARKABLE = ['pending', 'expired', 'cancelled', 'failed'];
const HAS_REFUNDS = ['paid', 'partially_refunded', 'refunded'];
// Refund rows reuse the payment-result labels.
const REFUND_STATUS: Record<string, string> = { pending: 'refund_pending', succeeded: 'refunded', failed: 'refund_failed' };

function Info({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className='min-w-0 space-y-0.5'>
      <div className='text-muted-foreground text-xs'>{label}</div>
      <div className='text-sm break-words'>{children}</div>
    </div>
  );
}

export function OrderDetailDialog({ order: initial, onClose }: { order: AdminOrder | null; onClose: () => void }) {
  return initial ? <OrderDetail key={initial.order_no} initial={initial} onClose={onClose} /> : null;
}

function OrderDetail({ initial, onClose }: { initial: AdminOrder; onClose: () => void }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [order, setOrder] = useState(initial);
  const [confirmCancel, setConfirmCancel] = useState(false);
  const [markOpen, setMarkOpen] = useState(false);
  const [refundOpen, setRefundOpen] = useState(false);
  const [resolveTarget, setResolveTarget] = useState<Refund | null>(null);
  const [eventsPage, setEventsPage] = useState(0);
  const [openEvent, setOpenEvent] = useState<number | null>(null);

  const sandbox = order.provider === 'sandbox';
  const remaining = refundableMicro(order);

  const events = useQuery({
    queryKey: ['commercial-admin', 'payment-events', order.order_no, eventsPage],
    queryFn: () => adminApi.listPaymentEvents(order.order_no, PAGE_SIZE, eventsPage * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const refunds = useQuery({
    queryKey: ['commercial-admin', 'refunds', order.order_no],
    queryFn: () => adminApi.listRefunds(order.order_no),
    enabled: HAS_REFUNDS.includes(order.status),
  });

  // The refund list comes with the order as it stands: a refund booked while its answer was lost shows up here.
  const [listedRefunds, setListedRefunds] = useState(refunds.data);
  if (refunds.data !== listedRefunds) {
    setListedRefunds(refunds.data);
    if (refunds.data?.order) setOrder(refunds.data.order);
  }

  const settled = (out: OrderActionResult | { order?: AdminOrder }) => {
    if (out.order) setOrder(out.order);
    refresh();
  };

  const sync = useMutation({
    mutationFn: () => adminApi.syncOrder(order.order_no),
    onSuccess: (out) => {
      settled(out);
      toast.success(t(`commercialAdmin.orderDetail.syncResult.${out.result}`, { defaultValue: out.result, status: out.trade_status || '-' }));
    },
    onError: (e) => toastError(e, t('commercialAdmin.orderDetail.sync')),
  });

  const cancel = useMutation({
    mutationFn: () => adminApi.cancelOrder(order.order_no),
    onSuccess: (out) => {
      settled(out);
      setConfirmCancel(false);
      toast.success(t(`commercialAdmin.orderDetail.cancelResult.${out.result}`, { defaultValue: out.result }));
    },
    onError: (e) => {
      setConfirmCancel(false);
      refresh();
      toastError(e, t('commercialAdmin.orderDetail.cancel'));
    },
  });

  const syncRefund = useMutation({
    mutationFn: (refundNo: string) => adminApi.syncRefund(refundNo),
    onSuccess: (out) => {
      settled(out);
      if (out.code === 'refund_unknown') toast.info(t('commercialAdmin.refund.unknown'));
      else toast.success(t(`commercialAdmin.status.${out.result ?? 'refund_pending'}`, { defaultValue: out.result }));
    },
    onError: (e) => {
      refresh();
      toastError(e, t('commercialAdmin.refund.sync'));
    },
  });

  const refundItems = refunds.data?.items ?? [];

  return (
    <Dialog open onOpenChange={(v) => !v && onClose()}>
      {/* minmax(0,1fr): otherwise the grid column grows to the widest table and the dialog content runs past its edge. */}
      <DialogContent className='grid-cols-[minmax(0,1fr)] sm:max-w-3xl'>
        <DialogHeader>
          <DialogTitle className='flex flex-wrap items-center gap-2 pr-6'>
            <span className='font-mono text-base break-all'>{order.order_no}</span>
            <StatusBadge status={order.status} />
          </DialogTitle>
          <DialogDescription>{t('commercialAdmin.orderDetail.description')}</DialogDescription>
        </DialogHeader>

        <div className='grid grid-cols-2 gap-4 sm:grid-cols-3'>
          <Info label={t('commercialAdmin.common.user')}>
            {order.user_email || '-'} <span className='text-muted-foreground font-mono text-xs'>#{order.user_id}</span>
          </Info>
          <Info label={t('commercialAdmin.orders.type')}>
            {t(`commercialAdmin.orders.types.${order.order_type}`, { defaultValue: order.order_type })}
            {order.plan_id ? <span className='text-muted-foreground font-mono text-xs'> · plan #{order.plan_id}</span> : null}
          </Info>
          <Info label={t('commercialAdmin.orders.provider')}>
            <span className='uppercase'>
              {order.provider}{order.pay_channel && ` / ${order.pay_channel}`}
            </span>
          </Info>
          <Info label={t('commercialAdmin.orders.amount')}>
            <span className='font-mono'>{formatUSD(order.amount_micro, 2)}</span>
          </Info>
          <Info label={t('commercialAdmin.orders.payable')}>
            <span className='font-mono'>{order.currency === 'USD' ? formatUSD(order.amount_micro, 2) : formatCNY(order.pay_amount_cny_cents)}</span>
          </Info>
          <Info label={t('commercialAdmin.orders.refunded')}>
            <span className='font-mono'>{formatUSD(order.refunded_micro ?? 0, 2)}</span>
          </Info>
          <Info label={t('commercialAdmin.orderDetail.tradeNo')}>
            {order.provider_trade_no ? (
              <span className='flex items-center gap-1 font-mono text-xs break-all'>
                {order.provider_trade_no}
                <CopyIconButton text={order.provider_trade_no} label={t('commercialAdmin.common.copy')} />
              </span>
            ) : (
              '-'
            )}
          </Info>
          <Info label={t('commercialAdmin.common.createdAt')}>{formatTime(order.created_at)}</Info>
          <Info label={t('commercialAdmin.orderDetail.paidAt')}>{formatTime(order.paid_at)}</Info>
          <Info label={t('commercialAdmin.orderDetail.expiresAt')}>{formatTime(order.expires_at)}</Info>
          {order.subscription_id ? <Info label={t('commercialAdmin.orderDetail.subscription')}>#{order.subscription_id}</Info> : null}
        </div>

        <div className='flex flex-wrap gap-2'>
          {!sandbox && (
            <Button size='sm' variant='outline' disabled={sync.isPending} onClick={() => sync.mutate()}>
              {sync.isPending ? t('commercialAdmin.common.processing') : t('commercialAdmin.orderDetail.sync')}
            </Button>
          )}
          {CANCELLABLE.includes(order.status) && (
            <Button size='sm' variant='outline' onClick={() => setConfirmCancel(true)}>
              {t('commercialAdmin.orderDetail.cancel')}
            </Button>
          )}
          {!sandbox && MARKABLE.includes(order.status) && (
            <Button size='sm' variant='outline' onClick={() => setMarkOpen(true)}>
              {t('commercialAdmin.orderDetail.markPaid')}
            </Button>
          )}
          {remaining > 0 && (
            <Button size='sm' variant='destructive' onClick={() => setRefundOpen(true)}>
              {t('commercialAdmin.orderDetail.refund')}
            </Button>
          )}
        </div>

        {HAS_REFUNDS.includes(order.status) && (
          <>
            <Separator />
            <section className='space-y-2'>
              <h3 className='text-sm font-semibold'>{t('commercialAdmin.orderDetail.refunds')}</h3>
              <div className='overflow-x-auto rounded-md border'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>{t('commercialAdmin.refund.refundNo')}</TableHead>
                      <TableHead>{t('commercialAdmin.refund.amount')}</TableHead>
                      <TableHead>{t('commercialAdmin.common.status')}</TableHead>
                      <TableHead>{t('commercialAdmin.refund.reason')}</TableHead>
                      <TableHead>{t('commercialAdmin.common.createdAt')}</TableHead>
                      <TableHead>{t('commercialAdmin.common.actions')}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    <QueryRows query={refunds} colSpan={6} count={refundItems.length} empty={t('commercialAdmin.orderDetail.noRefunds')}>
                      {refundItems.map((r) => (
                        <TableRow key={r.id}>
                          <TableCell className='font-mono text-xs'>
                            {r.refund_no}
                            {r.offline && <span className='text-muted-foreground'> · {t('commercialAdmin.refund.offlineTag')}</span>}
                          </TableCell>
                          <TableCell className='font-mono text-xs'>{formatUSD(r.amount_micro, 2)}</TableCell>
                          <TableCell>
                            <StatusBadge status={REFUND_STATUS[r.status] ?? r.status} />
                          </TableCell>
                          <TableCell className='max-w-56 text-xs whitespace-normal'>
                            {r.reason}
                            {r.failure_reason && <div className='text-destructive break-words'>{r.failure_reason}</div>}
                          </TableCell>
                          <TableCell className='text-muted-foreground font-mono text-xs'>{formatTime(r.created_at)}</TableCell>
                          <TableCell>
                            {r.status === 'pending' && (
                              <div className='flex gap-1'>
                                {!r.offline && (
                                  <Button size='sm' variant='outline' className='h-7 text-xs' disabled={syncRefund.isPending} onClick={() => syncRefund.mutate(r.refund_no)}>
                                    {t('commercialAdmin.refund.sync')}
                                  </Button>
                                )}
                                <Button size='sm' variant='outline' className='h-7 text-xs' onClick={() => setResolveTarget(r)}>
                                  {t('commercialAdmin.refund.resolve')}
                                </Button>
                              </div>
                            )}
                          </TableCell>
                        </TableRow>
                      ))}
                    </QueryRows>
                  </TableBody>
                </Table>
              </div>
            </section>
          </>
        )}

        <Separator />
        <section className='space-y-2'>
          <h3 className='text-sm font-semibold'>{t('commercialAdmin.orderDetail.events')}</h3>
          <div className='overflow-x-auto rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t('commercialAdmin.common.time')}</TableHead>
                  <TableHead>{t('commercialAdmin.orderDetail.eventType')}</TableHead>
                  <TableHead>{t('commercialAdmin.orderDetail.verified')}</TableHead>
                  <TableHead>{t('commercialAdmin.orderDetail.result')}</TableHead>
                  <TableHead>{t('commercialAdmin.common.detail')}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                <QueryRows query={events} colSpan={5} count={events.data?.items.length ?? 0} empty={t('commercialAdmin.orderDetail.noEvents')}>
                  {events.data?.items.map((ev) => (
                    <Fragment key={ev.id}>
                      <TableRow>
                        <TableCell className='text-muted-foreground font-mono text-xs'>{formatTime(ev.created_at)}</TableCell>
                        <TableCell className='text-xs'>{t(`commercialAdmin.orderDetail.eventTypes.${ev.event_type}`, { defaultValue: ev.event_type })}</TableCell>
                        <TableCell className='text-xs'>{ev.verified ? t('commercialAdmin.common.yes') : t('commercialAdmin.common.no')}</TableCell>
                        <TableCell>{ev.result ? <StatusBadge status={ev.result} /> : '-'}</TableCell>
                        <TableCell>
                          <Button size='sm' variant='ghost' className='h-7 text-xs' onClick={() => setOpenEvent(openEvent === ev.id ? null : ev.id)}>
                            {openEvent === ev.id ? t('commercialAdmin.common.hide') : t('commercialAdmin.common.show')}
                          </Button>
                        </TableCell>
                      </TableRow>
                      {openEvent === ev.id && (
                        <TableRow>
                          <TableCell colSpan={5} className='whitespace-normal'>
                            <JsonBlock value={ev.detail} />
                          </TableCell>
                        </TableRow>
                      )}
                    </Fragment>
                  ))}
                </QueryRows>
              </TableBody>
            </Table>
          </div>
          <Pager page={eventsPage} total={events.data?.total ?? 0} onPage={setEventsPage} />
        </section>

        <ConfirmDialog
          open={confirmCancel}
          onOpenChange={setConfirmCancel}
          title={t('commercialAdmin.orderDetail.cancelTitle')}
          desc={t('commercialAdmin.orderDetail.cancelDesc')}
          cancelBtnText={t('common.buttons.cancel')}
          confirmText={t('commercialAdmin.orderDetail.cancel')}
          destructive
          isLoading={cancel.isPending}
          handleConfirm={() => cancel.mutate()}
        />
        {markOpen && <MarkPaidDialog order={order} onClose={() => setMarkOpen(false)} onDone={settled} />}
        {refundOpen && (
          <RefundDialog
            order={order}
            refunds={refunds.data?.items}
            open={refundOpen}
            onOpenChange={setRefundOpen}
            onDone={(next) => {
              if (next) setOrder(next);
              setRefundOpen(false);
            }}
          />
        )}
        {resolveTarget && <ResolveRefundDialog refund={resolveTarget} onClose={() => setResolveTarget(null)} onDone={settled} />}
      </DialogContent>
    </Dialog>
  );
}

function MarkPaidDialog({ order, onClose, onDone }: { order: AdminOrder; onClose: () => void; onDone: (out: OrderActionResult) => void }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const [tradeNo, setTradeNo] = useState('');
  const [note, setNote] = useState('');
  const [checked, setChecked] = useState(false);
  const [confirming, setConfirming] = useState(false);

  const mark = useMutation({
    mutationFn: () => adminApi.markOrderPaid(order.order_no, tradeNo.trim(), note.trim()),
    onSuccess: (out) => {
      onDone(out);
      toast.success(t(`commercialAdmin.orderDetail.markResult.${out.result}`, { defaultValue: out.result }));
      onClose();
    },
    onError: (e) => {
      setConfirming(false);
      toastError(e, t('commercialAdmin.orderDetail.markPaid'));
    },
  });

  const noteLength = [...note.trim()].length;
  const valid = tradeNo.trim() !== '' && new TextEncoder().encode(tradeNo.trim()).length <= 128 && noteLength > 0 && noteLength <= 500 && checked;

  return (
    <Dialog open onOpenChange={(v) => !v && !mark.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t('commercialAdmin.orderDetail.markPaidTitle')}</DialogTitle>
          <DialogDescription>{t('commercialAdmin.orderDetail.markPaidDesc', { amount: formatUSD(order.amount_micro, 2) })}</DialogDescription>
        </DialogHeader>
        <div className='space-y-4'>
          <FormField id='mark-trade-no' label={t('commercialAdmin.orderDetail.tradeNo')} hint={t('commercialAdmin.orderDetail.tradeNoHint')}>
            <Input id='mark-trade-no' value={tradeNo} maxLength={128} onChange={(e) => setTradeNo(e.target.value)} />
          </FormField>
          <FormField
            id='mark-note'
            label={t('commercialAdmin.common.note')}
            hint={t('commercialAdmin.common.charCount', { count: noteLength, max: 500 })}
            error={noteLength > 500 ? t('commercialAdmin.common.tooLong', { max: 500 }) : undefined}
          >
            <Textarea id='mark-note' value={note} rows={3} onChange={(e) => setNote(e.target.value)} />
          </FormField>
          <div className='flex items-start gap-2'>
            <Checkbox id='mark-checked' checked={checked} onCheckedChange={(v) => setChecked(v === true)} />
            <Label htmlFor='mark-checked' className='leading-snug'>
              {t('commercialAdmin.orderDetail.markPaidCheck')}
            </Label>
          </div>
        </div>
        <DialogFooter>
          <Button variant='outline' onClick={onClose}>
            {t('common.buttons.cancel')}
          </Button>
          <Button disabled={!valid} onClick={() => setConfirming(true)}>
            {t('commercialAdmin.orderDetail.markPaid')}
          </Button>
        </DialogFooter>
        <ConfirmDialog
          open={confirming}
          onOpenChange={setConfirming}
          title={t('commercialAdmin.orderDetail.markPaidConfirmTitle')}
          desc={t('commercialAdmin.orderDetail.markPaidConfirmDesc', { orderNo: order.order_no, amount: formatUSD(order.amount_micro, 2) })}
          cancelBtnText={t('common.buttons.cancel')}
          confirmText={t('common.buttons.confirm')}
          destructive
          isLoading={mark.isPending}
          handleConfirm={() => mark.mutate()}
        />
      </DialogContent>
    </Dialog>
  );
}

function ResolveRefundDialog({ refund, onClose, onDone }: { refund: Refund; onClose: () => void; onDone: (out: { order?: AdminOrder }) => void }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const [status, setStatus] = useState<'succeeded' | 'failed'>('succeeded');
  const [note, setNote] = useState('');
  const noteLength = [...note.trim()].length;

  const resolve = useMutation({
    mutationFn: () => adminApi.resolveRefund(refund.refund_no, status, note.trim()),
    onSuccess: (out) => {
      onDone(out);
      toast.success(t(status === 'succeeded' ? 'commercialAdmin.status.refunded' : 'commercialAdmin.status.refund_failed'));
      onClose();
    },
    onError: (e) => toastError(e, t('commercialAdmin.refund.resolve')),
  });

  return (
    <Dialog open onOpenChange={(v) => !v && !resolve.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t('commercialAdmin.refund.resolveTitle', { refundNo: refund.refund_no })}</DialogTitle>
          <DialogDescription>{t('commercialAdmin.refund.resolveDesc')}</DialogDescription>
        </DialogHeader>
        <div className='space-y-4'>
          <RadioGroup value={status} onValueChange={(v) => setStatus(v === 'failed' ? 'failed' : 'succeeded')} className='flex flex-wrap gap-4'>
            <div className='flex items-center gap-2'>
              <RadioGroupItem id='resolve-succeeded' value='succeeded' />
              <Label htmlFor='resolve-succeeded'>{t('commercialAdmin.refund.resolveSucceeded')}</Label>
            </div>
            <div className='flex items-center gap-2'>
              <RadioGroupItem id='resolve-failed' value='failed' />
              <Label htmlFor='resolve-failed'>{t('commercialAdmin.refund.resolveFailed')}</Label>
            </div>
          </RadioGroup>
          <FormField
            id='resolve-note'
            label={t('commercialAdmin.common.note')}
            hint={t('commercialAdmin.common.charCount', { count: noteLength, max: 500 })}
            error={noteLength > 500 ? t('commercialAdmin.common.tooLong', { max: 500 }) : undefined}
          >
            <Textarea id='resolve-note' value={note} rows={3} onChange={(e) => setNote(e.target.value)} />
          </FormField>
        </div>
        <DialogFooter>
          <Button variant='outline' onClick={onClose}>
            {t('common.buttons.cancel')}
          </Button>
          <Button variant='destructive' disabled={noteLength === 0 || noteLength > 500 || resolve.isPending} onClick={() => resolve.mutate()}>
            {resolve.isPending ? t('commercialAdmin.common.processing') : t('common.buttons.confirm')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
