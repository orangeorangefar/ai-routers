// 职责: Owner 操作审计日志：按动作与日期区间筛选、分页，逐行展开 JSON 详情。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/shared.tsx
//   internal/commercial/handlers_audit.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   动作列表与后端 Audit 调用里的名字一致；from/to 按 YYYY-MM-DD（quota_timezone）由后端筛选。
import { Fragment, useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { adminApi } from './admin-api';
import { formatTime } from './hooks';
import { JsonBlock, PAGE_SIZE, Pager, QueryRows } from './shared';

const ACTIONS = [
  'settings.update',
  'smtp.test',
  'order.sync',
  'order.cancel',
  'order.mark_paid',
  'refund.create',
  'refund.list',
  'refund.sync',
  'refund.resolve',
  'wallet.adjust',
  'wallet.set_daily_spend_cap',
  'wallet.clear_daily_spend_cap',
  'subscription.cancel',
  'plan.create',
  'plan.update',
  'plan.enable',
  'plan.disable',
  'plan.delete',
  'call_price.create',
  'call_price.update',
  'call_price.delete',
  'redeem.batch_create',
  'redeem.delete',
  'announcement.create',
  'announcement.update',
  'announcement.delete',
  'legal_doc.update',
  'report.export',
  'mfa.admin_reset',
  'mfa.enable',
  'mfa.disable',
  'mfa.regenerate_recovery_codes',
  'session.revoke_user',
  'session.revoke_all',
  'account.delete',
];
const ALL = 'all';

export function AuditTab() {
  const { t } = useTranslation();
  const [action, setAction] = useState(ALL);
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');
  const [page, setPage] = useState(0);
  const [open, setOpen] = useState<number | null>(null);

  const logs = useQuery({
    queryKey: ['commercial-admin', 'audit-logs', action, from, to, page],
    queryFn: () => adminApi.listAuditLogs(action === ALL ? '' : action, PAGE_SIZE, page * PAGE_SIZE, from || undefined, to || undefined),
    placeholderData: keepPreviousData,
  });
  const items = logs.data?.items ?? [];

  return (
    <Card>
      <CardHeader className='flex flex-wrap items-start justify-between gap-3'>
        <div className='min-w-0 space-y-1.5'>
          <CardTitle>{t('commercialAdmin.tabs.audit')}</CardTitle>
          <CardDescription>{t('commercialAdmin.audit.desc')}</CardDescription>
        </div>
        <div className='flex flex-wrap items-center gap-2'>
          <Input
            type='date'
            value={from}
            aria-label={t('commercialAdmin.audit.fromDate')}
            className='h-8 w-36 text-xs'
            onChange={(e) => {
              setFrom(e.target.value);
              setPage(0);
            }}
          />
          <Input
            type='date'
            value={to}
            aria-label={t('commercialAdmin.audit.toDate')}
            className='h-8 w-36 text-xs'
            onChange={(e) => {
              setTo(e.target.value);
              setPage(0);
            }}
          />
          {(from || to) && (
            <Button
              size='sm'
              variant='ghost'
              className='h-8 px-2 text-xs'
              onClick={() => {
                setFrom('');
                setTo('');
                setPage(0);
              }}
            >
              {t('commercialAdmin.audit.clearDates')}
            </Button>
          )}
          <Select
            value={action}
            onValueChange={(v) => {
              setAction(v);
              setPage(0);
            }}
          >
            <SelectTrigger size='sm' className='w-60' aria-label={t('commercialAdmin.audit.action')}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL}>{t('commercialAdmin.audit.allActions')}</SelectItem>
              {ACTIONS.map((a) => (
                <SelectItem key={a} value={a} className='font-mono text-xs'>
                  {a}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </CardHeader>
      <CardContent>
        <div className='overflow-x-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('commercialAdmin.common.time')}</TableHead>
                <TableHead>{t('commercialAdmin.audit.actor')}</TableHead>
                <TableHead>{t('commercialAdmin.audit.action')}</TableHead>
                <TableHead>{t('commercialAdmin.audit.target')}</TableHead>
                <TableHead>IP</TableHead>
                <TableHead>{t('commercialAdmin.common.detail')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              <QueryRows query={logs} colSpan={6} count={items.length} empty={t('commercialAdmin.audit.empty')}>
                {items.map((log) => (
                  <Fragment key={log.id}>
                    <TableRow>
                      <TableCell className='text-muted-foreground font-mono text-xs'>{formatTime(log.created_at)}</TableCell>
                      <TableCell className='font-mono text-xs'>#{log.actor_user_id}</TableCell>
                      <TableCell className='font-mono text-xs'>{log.action}</TableCell>
                      <TableCell className='font-mono text-xs'>
                        {log.target_type}
                        {log.target_id ? `:${log.target_id}` : ''}
                      </TableCell>
                      <TableCell className='font-mono text-xs'>{log.ip || '-'}</TableCell>
                      <TableCell>
                        <Button size='sm' variant='ghost' className='h-7 text-xs' onClick={() => setOpen(open === log.id ? null : log.id)}>
                          {open === log.id ? t('commercialAdmin.common.hide') : t('commercialAdmin.common.show')}
                        </Button>
                      </TableCell>
                    </TableRow>
                    {open === log.id && (
                      <TableRow>
                        <TableCell colSpan={6} className='whitespace-normal'>
                          <JsonBlock value={log.detail} />
                        </TableCell>
                      </TableRow>
                    )}
                  </Fragment>
                ))}
              </QueryRows>
            </TableBody>
          </Table>
        </div>
        <Pager page={page} total={logs.data?.total ?? 0} onPage={setPage} />
      </CardContent>
    </Card>
  );
}
