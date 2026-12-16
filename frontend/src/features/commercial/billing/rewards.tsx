// 职责: 兑换码核销卡片与邀请返佣页（邀请码、注册链接、返佣规则与最近记录）。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/features/commercial/billing/payment.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   被邀请人邮箱由后端打码（a***@example.com），前端原样显示，不要拼用户 ID 之类的替代标识。
//   返佣记录支持后端分页（limit/offset + records_total）。
//   累计返佣是扣掉退款扣回后的净额；规则按后端返回的首单、单笔封顶和每人累计上限逐条写明，不写「可能」之类的猜测。
import { useState } from 'react';
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Gift } from 'lucide-react';
import { toast } from 'sonner';
import { appPath } from '@/lib/app-path';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { commercialUserApi, formatUSD, type InviteOverview } from '../api';
import { formatDateTime } from '../dates';
import { apiErrorInfo, errorMessage } from '../errors';
import { CopyIconButton, LoadError, Pager, StatusRow } from './parts';
import { invalidateBilling } from './payment';

export function RedeemCard() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [code, setCode] = useState('');
  const [error, setError] = useState('');
  const redeem = useMutation({
    mutationFn: (value: string) => commercialUserApi.claimRedeemCode(value),
    onSuccess: (res) => {
      setCode('');
      setError('');
      invalidateBilling(queryClient);
      toast.success(t('commercial.billing.redeem.success', { amount: formatUSD(res.credited_micro, 2) }));
    },
    onError: (err) => {
      const { status } = apiErrorInfo(err);
      setError(
        status === 409
          ? t('commercial.billing.redeem.alreadyClaimed')
          : status === 400
            ? t('commercial.billing.redeem.invalid')
            : errorMessage(t, err)
      );
    },
  });

  return (
    <Card className='max-w-xl'>
      <CardHeader>
        <CardTitle className='flex items-center gap-2'>
          <Gift className='size-4' />
          {t('commercial.billing.redeem.title')}
        </CardTitle>
        <CardDescription>{t('commercial.billing.redeem.subtitle')}</CardDescription>
      </CardHeader>
      <CardContent className='space-y-2'>
        <form
          className='flex flex-col gap-3 sm:flex-row'
          onSubmit={(e) => {
            e.preventDefault();
            if (code.trim()) redeem.mutate(code.trim());
          }}
        >
          <Input
            value={code}
            onChange={(e) => setCode(e.target.value)}
            placeholder={t('commercial.billing.redeem.placeholder')}
            aria-label={t('commercial.billing.redeem.title')}
            className='font-mono uppercase placeholder:font-sans placeholder:normal-case'
            data-testid='redeem-code'
          />
          <Button type='submit' disabled={!code.trim() || redeem.isPending}>
            {t('commercial.billing.redeem.submit')}
          </Button>
        </form>
        {error && (
          <p role='alert' className='text-destructive text-sm'>
            {error}
          </p>
        )}
      </CardContent>
    </Card>
  );
}

const INVITE_PAGE_SIZE = 20;

export function InvitesTab() {
  const { t, i18n } = useTranslation();
  const [page, setPage] = useState(0);
  // The same caps the backend applies when it pays a rebate (store_rebates.go payRebateTx).
  const rebateRule = (d: InviteOverview) => {
    const amount = formatUSD(d.rebate_fixed_cap_micro > 0 ? Math.min(d.rebate_fixed_micro, d.rebate_fixed_cap_micro) : d.rebate_fixed_micro, 2);
    const percent = d.rebate_percent;
    const rule =
      d.rebate_mode === 'fixed'
        ? d.rebate_first_order_only
          ? t('commercial.billing.invites.rebateFixedFirst', { amount })
          : t('commercial.billing.invites.rebateFixedEvery', { amount })
        : d.rebate_first_order_only
          ? t('commercial.billing.invites.rebatePercentFirst', { percent })
          : t('commercial.billing.invites.rebatePercentEvery', { percent });
    if (d.rebate_max_per_invitee_micro <= 0) return rule;
    return `${rule} ${t('commercial.billing.invites.rebateInviteeCap', { amount: formatUSD(d.rebate_max_per_invitee_micro, 2) })}`;
  };
  const query = useQuery({
    queryKey: ['commercial', 'invites', page],
    queryFn: () => commercialUserApi.getInvites(INVITE_PAGE_SIZE, page * INVITE_PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const data = query.data;
  const records = data?.records ?? [];
  const link = data?.invite_code ? `${window.location.origin}${appPath('/sign-up')}?ref=${encodeURIComponent(data.invite_code)}` : '';

  return (
    <div className='space-y-6'>
      <Card>
        <CardHeader>
          <CardTitle>{t('commercial.billing.invites.title')}</CardTitle>
          <CardDescription>{t('commercial.billing.invites.subtitle')}</CardDescription>
        </CardHeader>
        <CardContent className='space-y-4'>
          {query.isPending ? (
            <Skeleton className='h-24 w-full' />
          ) : !data ? (
            <LoadError error={query.error} onRetry={query.refetch} />
          ) : (
            <>
              <div className='grid gap-4 sm:grid-cols-3'>
                <div className='rounded-lg border p-4'>
                  <div className='text-muted-foreground text-xs'>{t('commercial.billing.invites.yourCode')}</div>
                  <div className='mt-1 flex items-center gap-1'>
                    <span className='font-mono text-xl font-semibold'>{data.invite_code || '—'}</span>
                    {data.invite_code && <CopyIconButton text={data.invite_code} label={t('commercial.billing.copy')} />}
                  </div>
                </div>
                <div className='rounded-lg border p-4'>
                  <div className='text-muted-foreground text-xs'>{t('commercial.billing.invites.invitedUsers')}</div>
                  <div className='mt-1 text-xl font-semibold tabular-nums'>{data.invited_count}</div>
                </div>
                <div className='rounded-lg border p-4'>
                  <div className='text-muted-foreground text-xs'>{t('commercial.billing.invites.totalRebates')}</div>
                  <div className='mt-1 font-mono text-xl font-semibold tabular-nums'>{formatUSD(data.total_rebate_micro, 2)}</div>
                </div>
              </div>
              <p className='text-muted-foreground text-sm'>
                {!data.rebate_enabled ? t('commercial.billing.invites.rebateOff') : rebateRule(data)}
              </p>
              {link && (
                <div className='space-y-1.5'>
                  <div className='text-sm font-medium'>{t('commercial.billing.invites.yourLink')}</div>
                  <div className='flex items-center gap-2'>
                    <Input readOnly value={link} className='font-mono text-xs' aria-label={t('commercial.billing.invites.yourLink')} />
                    <CopyIconButton text={link} label={t('commercial.billing.copy')} />
                  </div>
                </div>
              )}
            </>
          )}
        </CardContent>
      </Card>

      {data && (
      <Card>
        <CardHeader>
          <CardTitle>{t('commercial.billing.invites.historyTitle')}</CardTitle>
          <CardDescription>{t('commercial.billing.invites.historyNote')}</CardDescription>
        </CardHeader>
        <CardContent>
          <div className='overflow-x-auto rounded-md border'>
            <table className='w-full min-w-[560px] text-left text-sm'>
              <thead className='bg-muted/50 border-b text-xs'>
                <tr>
                  <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.ledger.time')}</th>
                  <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.invites.invitee')}</th>
                  <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.invites.orderAmount')}</th>
                  <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.invites.rebateAmount')}</th>
                </tr>
              </thead>
              <tbody className='divide-y'>
                <StatusRow query={query} colSpan={4} isEmpty={!records.length} emptyText={t('commercial.billing.invites.empty')} />
                {records.map((r) => (
                  <tr key={r.id}>
                    <td className='text-muted-foreground px-3 py-2.5 text-xs whitespace-nowrap'>{formatDateTime(r.created_at, i18n.language)}</td>
                    <td className='px-3 py-2.5 text-xs'>{r.invitee_email || '—'}</td>
                    <td className='px-3 py-2.5 text-right font-mono text-xs tabular-nums'>{formatUSD(r.order_amount_micro, 2)}</td>
                    <td
                      className={`px-3 py-2.5 text-right font-mono text-xs font-medium tabular-nums ${
                        r.rebate_amount_micro > 0 ? 'text-emerald-600 dark:text-emerald-400' : ''
                      }`}
                    >
                      {r.rebate_amount_micro > 0 ? '+' : ''}
                      {formatUSD(r.rebate_amount_micro, 4)}
                      {r.reversed_micro > 0 && (
                        <div className='text-muted-foreground font-normal'>
                          {t('commercial.billing.invites.reversed', { amount: formatUSD(r.reversed_micro, 4) })}
                        </div>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <Pager page={page} pageSize={INVITE_PAGE_SIZE} total={data.records_total ?? records.length} onPage={setPage} />
        </CardContent>
      </Card>
      )}
    </div>
  );
}
