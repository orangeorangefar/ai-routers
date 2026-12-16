// 职责: 单个用户的管理对话框：每日消费上限与今日消费、当前订阅与取消（可按比例退回钱包）、重置 MFA、撤销会话、查看并导出该用户扣费明细。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/utils.ts
//   internal/commercial/handlers_plans.go
//   internal/commercial/handlers_mfa.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   后端 /manage/reports/export 支持 ?user_id= 筛选，前端只下载该用户的报表 CSV。
import { useState, type ReactNode } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Separator } from '@/components/ui/separator';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { formatUSD, type CommercialWallet } from '../api';
import { adminApi } from './admin-api';
import { downloadBlob, formatTime, useAdminErrors, useRefreshAdmin } from './hooks';
import { FormField, QueryBlock, StatusBadge } from './shared';
import { errorInfo, filterCsvByColumn, microToUsdInput, parseCsv, reportExportIncomplete, usdToMicro } from './utils';

function Section({ title, description, children }: { title: string; description?: string; children: ReactNode }) {
  return (
    <section className='space-y-3'>
      <div>
        <h3 className='text-sm font-semibold'>{title}</h3>
        {description && <p className='text-muted-foreground text-xs'>{description}</p>}
      </div>
      {children}
    </section>
  );
}

export function UserDialog({ wallet, onClose }: { wallet: CommercialWallet; onClose: () => void }) {
  const { t } = useTranslation();
  return (
    <Dialog open onOpenChange={(v) => !v && onClose()}>
      {/* minmax(0,1fr): otherwise the grid column grows to the widest table and the dialog content runs past its edge. */}
      <DialogContent className='grid-cols-[minmax(0,1fr)] sm:max-w-2xl'>
        <DialogHeader>
          <DialogTitle className='pr-6 break-all'>{wallet.user_email || t('commercialAdmin.common.userId', { id: wallet.user_id })}</DialogTitle>
          <DialogDescription>
            #{wallet.user_id} · {t('commercialAdmin.wallets.balance')} {formatUSD(wallet.balance_micro, 4)}
          </DialogDescription>
        </DialogHeader>
        <SpendCapSection userId={wallet.user_id} />
        <Separator />
        <SubscriptionSection userId={wallet.user_id} />
        <Separator />
        <SecuritySection userId={wallet.user_id} />
        <Separator />
        <ChargesSection userId={wallet.user_id} />
      </DialogContent>
    </Dialog>
  );
}

function SpendCapSection({ userId }: { userId: number }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const cap = useQuery({
    queryKey: ['commercial-admin', 'daily-spend-cap', userId],
    queryFn: () => adminApi.getDailySpendCap(userId),
  });
  const [input, setInput] = useState('');
  const micro = usdToMicro(input);
  const valid = micro !== null && micro >= 0 && micro <= 1_000_000_000_000;

  const save = useMutation({
    mutationFn: () => adminApi.setDailySpendCap(userId, micro ?? 0),
    onSuccess: () => {
      toast.success(t('commercialAdmin.user.capSaved'));
      setInput('');
      refresh();
    },
    onError: (e) => toastError(e, t('commercialAdmin.user.capTitle')),
  });
  const clear = useMutation({
    mutationFn: () => adminApi.clearDailySpendCap(userId),
    onSuccess: () => {
      toast.success(t('commercialAdmin.user.capCleared'));
      refresh();
    },
    onError: (e) => toastError(e, t('commercialAdmin.user.capTitle')),
  });

  const c = cap.data;
  const money = (m: number) => (m === 0 ? t('commercialAdmin.user.unlimited') : formatUSD(m, 2));

  return (
    <Section title={t('commercialAdmin.user.capTitle')} description={t('commercialAdmin.user.capDesc')}>
      <QueryBlock query={cap} count={c ? 1 : 0} empty={t('commercialAdmin.common.noData')}>
        {c && (
          <div className='grid grid-cols-2 gap-3 text-sm sm:grid-cols-4'>
            <div>
              <div className='text-muted-foreground text-xs'>{t('commercialAdmin.user.capEffective')}</div>
              <div className='font-mono'>{money(c.effective_daily_spend_cap_micro)}</div>
            </div>
            <div>
              <div className='text-muted-foreground text-xs'>{t('commercialAdmin.user.capOverride')}</div>
              <div className='font-mono'>{c.daily_spend_cap_micro === null ? t('commercialAdmin.user.capFollowDefault') : money(c.daily_spend_cap_micro)}</div>
            </div>
            <div>
              <div className='text-muted-foreground text-xs'>{t('commercialAdmin.user.capDefault')}</div>
              <div className='font-mono'>{money(c.default_daily_spend_cap_micro)}</div>
            </div>
            <div>
              <div className='text-muted-foreground text-xs'>{t('commercialAdmin.user.spentToday', { day: c.day })}</div>
              <div className='font-mono'>
                {formatUSD(c.spent_micro, 4)}
                {c.pending_estimate_micro > 0 && (
                  <span className='text-muted-foreground text-xs'> +{formatUSD(c.pending_estimate_micro, 4)}</span>
                )}
              </div>
            </div>
          </div>
        )}
      </QueryBlock>
      <div className='flex flex-wrap items-end gap-2'>
        <FormField id={`cap-${userId}`} label={t('commercialAdmin.user.capInput')} hint={t('commercialAdmin.user.capInputHint')} className='w-56'>
          <Input
            id={`cap-${userId}`}
            inputMode='decimal'
            placeholder={c?.daily_spend_cap_micro != null ? microToUsdInput(c.daily_spend_cap_micro) : ''}
            value={input}
            aria-invalid={Boolean(input) && !valid}
            onChange={(e) => setInput(e.target.value)}
          />
        </FormField>
        <Button size='sm' disabled={!input || !valid || save.isPending} onClick={() => save.mutate()}>
          {t('common.buttons.save')}
        </Button>
        <Button size='sm' variant='outline' disabled={c?.daily_spend_cap_micro == null || clear.isPending} onClick={() => clear.mutate()}>
          {t('commercialAdmin.user.capClear')}
        </Button>
      </div>
    </Section>
  );
}

function SubscriptionSection({ userId }: { userId: number }) {
  const { t, i18n } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [confirming, setConfirming] = useState(false);
  const [prorated, setProrated] = useState(true);
  const sub = useQuery({
    queryKey: ['commercial-admin', 'subscription', userId],
    queryFn: () => adminApi.getSubscription(userId),
  });

  const cancel = useMutation({
    mutationFn: () => adminApi.cancelSubscription(userId, prorated),
    onSuccess: (out) => {
      setConfirming(false);
      toast.success(t('commercialAdmin.user.subCancelled', { amount: formatUSD(out.refund_micro, 2) }));
      refresh();
    },
    onError: (e) => {
      toastError(e, t('commercialAdmin.user.subCancel'));
      // The plan's payment went back through the gateway: leave the dialog open on a cancel without a refund.
      if (errorInfo(e).code === 'plan_payment_refunded') setProrated(false);
      else setConfirming(false);
    },
  });

  const s = sub.data?.subscription;
  const refundable = sub.data?.prorated_refund_micro ?? 0;
  const name = s ? (i18n.language.startsWith('zh') ? s.plan_name_zh || s.plan_name_en : s.plan_name_en || s.plan_name_zh) || s.plan_slug || `#${s.plan_id}` : '';

  return (
    <Section title={t('commercialAdmin.user.subTitle')}>
      <QueryBlock query={sub} count={s ? 1 : 0} empty={t('commercialAdmin.user.noSub')}>
        {s && (
          <div className='space-y-3'>
            <div className='grid grid-cols-2 gap-3 text-sm sm:grid-cols-4'>
              <div className='min-w-0'>
                <div className='text-muted-foreground text-xs'>{t('commercialAdmin.user.plan')}</div>
                <div className='break-words'>{name}</div>
              </div>
              <div>
                <div className='text-muted-foreground text-xs'>{t('commercialAdmin.common.status')}</div>
                <StatusBadge status={s.status} />
              </div>
              <div>
                <div className='text-muted-foreground text-xs'>{t('commercialAdmin.user.expires')}</div>
                <div className='font-mono text-xs'>{formatTime(s.expires_at)}</div>
              </div>
              <div>
                <div className='text-muted-foreground text-xs'>{t('commercialAdmin.user.periodUsed')}</div>
                <div className='font-mono text-xs'>
                  {formatUSD(s.period_used_micro, 2)} / {formatUSD(s.period_quota_micro ?? s.monthly_quota_micro, 2)}
                </div>
              </div>
            </div>
            <Button size='sm' variant='destructive' onClick={() => setConfirming(true)}>
              {t('commercialAdmin.user.subCancel')}
            </Button>
          </div>
        )}
      </QueryBlock>
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={t('commercialAdmin.user.subCancelTitle')}
        desc={t('commercialAdmin.user.subCancelDesc')}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('commercialAdmin.user.subCancel')}
        destructive
        isLoading={cancel.isPending}
        handleConfirm={() => cancel.mutate()}
      >
        <div className='flex items-start gap-2'>
          <Checkbox id={`prorated-${userId}`} checked={prorated} onCheckedChange={(v) => setProrated(v === true)} />
          <Label htmlFor={`prorated-${userId}`} className='leading-snug'>
            {t('commercialAdmin.user.prorated', { amount: formatUSD(refundable, 2) })}
          </Label>
        </div>
      </ConfirmDialog>
    </Section>
  );
}

function SecuritySection({ userId }: { userId: number }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const [confirm, setConfirm] = useState<'mfa' | 'sessions' | null>(null);

  const resetMfa = useMutation({
    mutationFn: () => adminApi.resetMfa(userId),
    onSuccess: (out) => {
      setConfirm(null);
      toast.success(out.reset ? t('commercialAdmin.user.mfaReset') : t('commercialAdmin.user.mfaNotEnabled'));
    },
    onError: (e) => {
      setConfirm(null);
      toastError(e, t('commercialAdmin.user.mfaResetBtn'));
    },
  });
  const revoke = useMutation({
    mutationFn: () => adminApi.revokeSessions(userId),
    onSuccess: () => {
      setConfirm(null);
      toast.success(t('commercialAdmin.user.sessionsRevoked'));
    },
    onError: (e) => {
      setConfirm(null);
      toastError(e, t('commercialAdmin.user.revokeBtn'));
    },
  });

  return (
    <Section title={t('commercialAdmin.user.securityTitle')} description={t('commercialAdmin.user.securityDesc')}>
      <div className='flex flex-wrap gap-2'>
        <Button size='sm' variant='outline' onClick={() => setConfirm('mfa')}>
          {t('commercialAdmin.user.mfaResetBtn')}
        </Button>
        <Button size='sm' variant='outline' onClick={() => setConfirm('sessions')}>
          {t('commercialAdmin.user.revokeBtn')}
        </Button>
      </div>
      <ConfirmDialog
        open={confirm !== null}
        onOpenChange={(v) => !v && setConfirm(null)}
        title={confirm === 'mfa' ? t('commercialAdmin.user.mfaResetBtn') : t('commercialAdmin.user.revokeBtn')}
        desc={confirm === 'mfa' ? t('commercialAdmin.user.mfaResetDesc') : t('commercialAdmin.user.revokeDesc')}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('common.buttons.confirm')}
        destructive
        isLoading={resetMfa.isPending || revoke.isPending}
        handleConfirm={() => (confirm === 'mfa' ? resetMfa.mutate() : revoke.mutate())}
      />
    </Section>
  );
}

const CHARGE_DAYS = ['7', '30', '90'];
const CHARGE_PREVIEW = 50;
// A row's amount is the first nonzero of these: usage at retail, plan sales, a credit refund, a forfeit or a bonus.
const CHARGE_AMOUNT = ['usage_retail_usd', 'plan_sales_usd', 'topup_refund_usd', 'forfeited_usd', 'bonus_usd'];
const CHARGE_PAID = ['plan_paid_usd', 'wallet_paid_usd'];
const REPORT_INCOMPLETE = 'report export incomplete';

function ChargesSection({ userId }: { userId: number }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const [days, setDays] = useState('30');

  const load = useMutation({
    mutationFn: async (range: string) => {
      const { blob } = await adminApi.downloadReport({ days: Number(range) }, userId);
      const text = await blob.text();
      // A cut-off export would pass for a complete one once filtered: the marker row has no user_id.
      if (reportExportIncomplete(text)) throw new Error(REPORT_INCOMPLETE);
      const out = filterCsvByColumn(text, 'user_id', String(userId));
      if (!out) throw new Error('report has no user_id column');
      const [header = [], ...rows] = parseCsv(out.text);
      const time = header.indexOf('time');
      rows.sort((a, b) => Date.parse(b[time] ?? '') - Date.parse(a[time] ?? ''));
      return { range, text: out.text, header, rows };
    },
    onError: (e) =>
      e instanceof Error && e.message === REPORT_INCOMPLETE
        ? toast.error(t('commercialAdmin.user.chargesIncomplete'))
        : toastError(e, t('commercialAdmin.user.chargesTitle')),
  });
  const data = load.data;
  const cell = (row: string[], column: string) => (data ? (row[data.header.indexOf(column)] ?? '') : '');
  const nonzero = (v: string) => v !== '' && Number(v) !== 0;
  const amount = (row: string[]) => CHARGE_AMOUNT.map((c) => cell(row, c)).find(nonzero) ?? '-';

  return (
    <Section title={t('commercialAdmin.user.chargesTitle')} description={t('commercialAdmin.user.chargesDesc')}>
      <div className='flex flex-wrap items-center gap-2'>
        <Select value={days} onValueChange={setDays}>
          <SelectTrigger size='sm' className='w-36' aria-label={t('commercialAdmin.user.chargesRange')}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {CHARGE_DAYS.map((d) => (
              <SelectItem key={d} value={d}>
                {t('commercialAdmin.overview.lastDays', { days: d })}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Button size='sm' variant='outline' disabled={load.isPending} onClick={() => load.mutate(days)}>
          {load.isPending ? t('commercialAdmin.common.processing') : t('commercialAdmin.user.chargesView')}
        </Button>
        <Button
          size='sm'
          variant='outline'
          disabled={!data || data.rows.length === 0}
          onClick={() => data && downloadBlob(new Blob([data.text], { type: 'text/csv;charset=utf-8' }), `ai-routers-user-${userId}-${data.range}d.csv`)}
        >
          {t('commercialAdmin.user.chargesExport')}
        </Button>
      </div>
      {data &&
        (data.rows.length === 0 ? (
          <p className='text-muted-foreground text-xs'>{t('commercialAdmin.user.chargesNone')}</p>
        ) : (
          <div className='space-y-1.5'>
            <p className='text-muted-foreground text-xs'>
              {t('commercialAdmin.user.chargesSummary', { days: data.range, count: data.rows.length, shown: Math.min(CHARGE_PREVIEW, data.rows.length) })}
            </p>
            <div className='max-h-72 overflow-auto rounded-md border'>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t('commercialAdmin.common.time')}</TableHead>
                    <TableHead>{t('commercialAdmin.user.chargeType')}</TableHead>
                    <TableHead>{t('commercialAdmin.user.chargeModel')}</TableHead>
                    {['amount', ...CHARGE_PAID].map((c) => (
                      <TableHead key={c} className='text-right'>
                        {t(`commercialAdmin.user.chargeColumns.${c}`)}
                      </TableHead>
                    ))}
                    <TableHead>{t('commercialAdmin.user.chargeRef')}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {data.rows.slice(0, CHARGE_PREVIEW).map((row, i) => (
                    <TableRow key={i}>
                      <TableCell className='text-muted-foreground font-mono text-xs'>{formatTime(cell(row, 'time'))}</TableCell>
                      <TableCell className='text-xs'>
                        {t(`commercialAdmin.user.chargeTypes.${cell(row, 'type')}`, { defaultValue: cell(row, 'type') })}
                      </TableCell>
                      <TableCell className='max-w-40 truncate font-mono text-xs' title={cell(row, 'model')}>
                        {cell(row, 'model') || '-'}
                      </TableCell>
                      <TableCell className='text-right font-mono text-xs'>{amount(row)}</TableCell>
                      {CHARGE_PAID.map((c) => (
                        <TableCell key={c} className='text-right font-mono text-xs'>
                          {nonzero(cell(row, c)) ? cell(row, c) : '-'}
                        </TableCell>
                      ))}
                      <TableCell className='max-w-40 truncate font-mono text-xs' title={cell(row, 'ref')}>
                        {cell(row, 'ref') || '-'}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          </div>
        ))}
    </Section>
  );
}
