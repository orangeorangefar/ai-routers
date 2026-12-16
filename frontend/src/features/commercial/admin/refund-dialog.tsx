// 职责: 订单退款对话框：全额或部分退款、线下退款登记、余额不足时强制扣回；退款单号在对话框内生成并在重试时沿用。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/utils.ts
//   frontend/src/features/commercial/admin/order-detail-dialog.tsx
//   internal/commercial/handlers_refunds.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   refund_no 是幂等键：没收到答复（断网、5xx）时必须用同一个单号重试，否则可能退两次。这个单号按订单记在模块级 Map 里，
//   关掉对话框再打开也沿用，直到收到答复或订单的退款记录里已经有它；网关明确失败、不支持原路退款或单号冲突后才换新单号。
//   202 refund_unknown 表示后端已受理、只是网关结果未知：退款记录里能看到它，不再沿用。202 会被 apiRequest 当成功返回，按 code 区分。
import { useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { nanoid } from 'nanoid';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group';
import { Switch } from '@/components/ui/switch';
import { formatUSD } from '../api';
import { adminApi, type AdminOrder, type Refund, type RefundInput } from './admin-api';
import { useAdminErrors, useRefreshAdmin } from './hooks';
import { FormField } from './shared';
import { errorInfo, refundNoReusable, refundableMicro, usdToMicro } from './utils';

// nanoid, not crypto.randomUUID: the console also runs over plain HTTP on a LAN.
const newRefundNo = () => `rf-${nanoid(20)}`;

// Refund numbers sent without an answer, by order number. They outlive the dialog so that reopening it sends the
// same number again: a refund the server booked is then replayed instead of booked a second time.
const unanswered = new Map<string, string>();

interface Props {
  order: AdminOrder;
  /** The order's refunds as last listed; a number found there was booked and is not sent again. */
  refunds?: Refund[];
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onDone: (order?: AdminOrder) => void;
}

export function RefundDialog({ order, refunds, open, onOpenChange, onDone }: Props) {
  const { t } = useTranslation();
  const { describe } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const remaining = refundableMicro(order);

  const [carried] = useState(() => {
    const no = unanswered.get(order.order_no);
    return no && !refunds?.some((r) => r.refund_no === no) ? no : null;
  });
  const [refundNo, setRefundNo] = useState(() => carried ?? newRefundNo());
  const [mode, setMode] = useState<'full' | 'partial'>('full');
  const [amountUsd, setAmountUsd] = useState('');
  const [reason, setReason] = useState('');
  const [offline, setOffline] = useState(false);
  const [providerRefundId, setProviderRefundId] = useState('');
  const [force, setForce] = useState(false);
  const [problem, setProblem] = useState<{ title: string; detail?: string; hint?: string } | null>(null);

  const amountMicro = mode === 'full' ? remaining : (usdToMicro(amountUsd) ?? 0);
  const reasonLength = [...reason.trim()].length;
  const amountValid = mode === 'full' || (amountMicro >= 1 && amountMicro <= remaining);
  const valid = remaining > 0 && amountValid && reasonLength > 0 && reasonLength <= 80 && providerRefundId.length <= 128;

  const refund = useMutation({
    mutationFn: () => {
      const input: RefundInput = {
        refund_no: refundNo,
        amount_micro: mode === 'full' ? 0 : amountMicro,
        reason: reason.trim(),
        force,
        offline,
      };
      if (offline && providerRefundId.trim()) input.provider_refund_id = providerRefundId.trim();
      return adminApi.createRefund(order.order_no, input);
    },
    onSuccess: (out) => {
      unanswered.delete(order.order_no);
      refresh();
      if (out.code === 'refund_unknown') {
        // 202: booked, gateway answer unknown. Keep the number in case the Owner sends it again.
        toast.info(t('commercialAdmin.refund.unknown'));
        onDone(out.order);
        return;
      }
      if (out.result === 'refund_failed') {
        setRefundNo(newRefundNo());
        setProblem({ title: t('commercialAdmin.errors.refund_failed'), detail: out.refund?.failure_reason || undefined });
        return;
      }
      const key = out.result === 'refund_pending' ? 'pending' : 'done';
      toast.success(t(`commercialAdmin.refund.${key}`, { amount: formatUSD(out.refund?.amount_micro, 2) }));
      if (out.replayed) toast.info(t('commercialAdmin.refund.replayed'));
      onDone(out.order);
    },
    onError: (e) => {
      refresh();
      const info = errorInfo(e);
      if (refundNoReusable(info) && (info.status === 0 || info.status >= 500)) unanswered.set(order.order_no, refundNo);
      else unanswered.delete(order.order_no);
      if (!refundNoReusable(info)) setRefundNo(newRefundNo());
      let hint: string | undefined;
      if (info.code === 'refund_not_supported') {
        setOffline(true);
        hint = t('commercialAdmin.refund.notSupportedHint');
      } else if (info.code === 'insufficient_balance') {
        hint = t('commercialAdmin.refund.insufficientHint');
      } else if (refundNoReusable(info) && (info.status === 0 || info.status >= 500)) {
        hint = t('commercialAdmin.refund.retryHint');
      }
      setProblem({ ...describe(e), hint });
    },
  });

  return (
    <Dialog open={open} onOpenChange={(v) => !refund.isPending && onOpenChange(v)}>
      <DialogContent className='sm:max-w-lg'>
        <DialogHeader>
          <DialogTitle>{t('commercialAdmin.refund.title', { orderNo: order.order_no })}</DialogTitle>
          <DialogDescription>
            {t('commercialAdmin.refund.remaining', { amount: formatUSD(remaining, 2), paid: formatUSD(order.amount_micro, 2) })}
          </DialogDescription>
        </DialogHeader>

        <div className='space-y-4'>
          {carried && (
            <Alert>
              <AlertTitle>{t('commercialAdmin.refund.carriedTitle')}</AlertTitle>
              <AlertDescription>{t('commercialAdmin.refund.carried', { refundNo: carried })}</AlertDescription>
            </Alert>
          )}
          <RadioGroup value={mode} onValueChange={(v) => setMode(v === 'partial' ? 'partial' : 'full')} className='flex flex-wrap gap-4'>
            <div className='flex items-center gap-2'>
              <RadioGroupItem id='refund-full' value='full' />
              <Label htmlFor='refund-full'>{t('commercialAdmin.refund.full')}</Label>
            </div>
            <div className='flex items-center gap-2'>
              <RadioGroupItem id='refund-partial' value='partial' />
              <Label htmlFor='refund-partial'>{t('commercialAdmin.refund.partial')}</Label>
            </div>
          </RadioGroup>

          {mode === 'partial' && (
            <FormField
              id='refund-amount'
              label={t('commercialAdmin.refund.amount')}
              error={amountUsd && !amountValid ? t('commercialAdmin.refund.amountRange', { max: formatUSD(remaining, 2) }) : undefined}
            >
              <Input
                id='refund-amount'
                inputMode='decimal'
                value={amountUsd}
                aria-invalid={Boolean(amountUsd) && !amountValid}
                onChange={(e) => setAmountUsd(e.target.value)}
              />
            </FormField>
          )}

          <FormField
            id='refund-reason'
            label={t('commercialAdmin.refund.reason')}
            hint={t('commercialAdmin.common.charCount', { count: reasonLength, max: 80 })}
            error={reasonLength > 80 ? t('commercialAdmin.common.tooLong', { max: 80 }) : undefined}
          >
            <Input id='refund-reason' value={reason} aria-invalid={reasonLength > 80} onChange={(e) => setReason(e.target.value)} />
          </FormField>

          <div className='flex items-start justify-between gap-3 rounded-md border p-3'>
            <div className='space-y-1'>
              <Label htmlFor='refund-offline'>{t('commercialAdmin.refund.offline')}</Label>
              <p className='text-muted-foreground text-xs'>{t('commercialAdmin.refund.offlineHint')}</p>
            </div>
            <Switch id='refund-offline' checked={offline} onCheckedChange={setOffline} />
          </div>

          {offline && (
            <FormField id='refund-provider-id' label={t('commercialAdmin.refund.providerRefundId')} hint={t('commercialAdmin.refund.providerRefundIdHint')}>
              <Input id='refund-provider-id' value={providerRefundId} maxLength={128} onChange={(e) => setProviderRefundId(e.target.value)} />
            </FormField>
          )}

          <div className='flex items-start gap-2'>
            <Checkbox id='refund-force' checked={force} onCheckedChange={(v) => setForce(v === true)} />
            <div className='space-y-1'>
              <Label htmlFor='refund-force'>{t('commercialAdmin.refund.force')}</Label>
              <p className='text-muted-foreground text-xs'>{t('commercialAdmin.refund.forceHint')}</p>
            </div>
          </div>

          <p className='text-muted-foreground text-xs break-all'>
            {t('commercialAdmin.refund.refundNo')}: <span className='font-mono'>{refundNo}</span>
          </p>

          {problem && (
            <Alert variant='destructive'>
              <AlertTitle>{problem.title}</AlertTitle>
              <AlertDescription>
                {problem.detail && <p className='break-words'>{problem.detail}</p>}
                {problem.hint && <p>{problem.hint}</p>}
              </AlertDescription>
            </Alert>
          )}
        </div>

        <DialogFooter>
          <Button variant='outline' disabled={refund.isPending} onClick={() => onOpenChange(false)}>
            {t('common.buttons.cancel')}
          </Button>
          <Button variant='destructive' disabled={!valid || refund.isPending} onClick={() => refund.mutate()}>
            {refund.isPending
              ? t('commercialAdmin.common.processing')
              : t(offline ? 'commercialAdmin.refund.submitOffline' : 'commercialAdmin.refund.submit', { amount: formatUSD(amountMicro, 2) })}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
