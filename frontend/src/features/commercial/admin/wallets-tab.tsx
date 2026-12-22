// 职责: 用户钱包列表：防抖搜索、分页、导出当前页 CSV、手工调账、全员下线，并打开单个用户的管理对话框。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/user-dialog.tsx
//   frontend/src/hooks/use-debounce.ts
//   frontend/src/features/auth/data/auth.ts
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   调账带 adjust_no：结果未知（断网、超时、5xx）后用同一金额重试只记一次账；改了金额就换新号，当作新的一笔。
import { useState } from 'react';
import { keepPreviousData, useMutation, useQuery } from '@tanstack/react-query';
import { Download, LogOut, Search } from 'lucide-react';
import { nanoid } from 'nanoid';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { useDebounce } from '@/hooks/use-debounce';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useSignOut } from '@/features/auth/data/auth';
import { formatUSD, microToUSD, type CommercialWallet } from '../api';
import { downloadSafeCsv } from '../csv';
import { adminApi } from './admin-api';
import { useAdminErrors, useRefreshAdmin } from './hooks';
import { FormField, PAGE_SIZE, Pager, QueryRows } from './shared';
import { UserDialog } from './user-dialog';
import { errorInfo, parseNumber } from './utils';

// nanoid, not crypto.randomUUID: the console also runs over plain HTTP on a LAN.
const newAdjustNo = () => `adj-${nanoid(20)}`;

export function WalletsTab() {
  const { t } = useTranslation();
  const [search, setSearch] = useState('');
  const q = useDebounce(search, 300);
  const [page, setPage] = useState(0);
  const [adjustTarget, setAdjustTarget] = useState<CommercialWallet | null>(null);
  const [manageTarget, setManageTarget] = useState<CommercialWallet | null>(null);

  const wallets = useQuery({
    queryKey: ['commercial-admin', 'wallets', q, page],
    queryFn: () => adminApi.listWallets(q, PAGE_SIZE, page * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const items = wallets.data?.items ?? [];

  const exportCsv = () =>
    downloadSafeCsv(
      `ai-routers-wallets-${new Date().toISOString().slice(0, 10)}.csv`,
      ['UserID', 'Email', 'BalanceUSD', 'InflightUSD', 'RechargedUSD', 'ConsumedUSD', 'InviteCode'],
      items.map((w) => [
        w.user_id,
        w.user_email || '',
        microToUSD(w.balance_micro).toFixed(4),
        microToUSD(w.inflight_micro).toFixed(4),
        microToUSD(w.total_recharged_micro).toFixed(2),
        microToUSD(w.total_consumed_micro).toFixed(4),
        w.invite_code,
      ])
    );

  return (
    <Card>
      <CardHeader className='flex flex-wrap items-center justify-between gap-3'>
        <CardTitle>{t('commercialAdmin.tabs.wallets')}</CardTitle>
        <div className='flex w-full flex-wrap items-center gap-2 sm:w-auto'>
          <div className='relative w-full sm:w-64'>
            <Search className='text-muted-foreground pointer-events-none absolute top-2.5 left-2.5 size-4' />
            <Input
              value={search}
              aria-label={t('commercialAdmin.wallets.search')}
              placeholder={t('commercialAdmin.wallets.search')}
              className='h-9 pl-8 text-xs'
              onChange={(e) => {
                setSearch(e.target.value);
                setPage(0);
              }}
            />
          </div>
          <Button size='sm' variant='outline' className='h-9 gap-1.5' disabled={items.length === 0} onClick={exportCsv}>
            <Download className='size-3.5' />
            {t('commercialAdmin.wallets.exportPage')}
          </Button>
          <RevokeAllButton />
        </div>
      </CardHeader>
      <CardContent>
        <div className='overflow-x-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('commercialAdmin.common.user')}</TableHead>
                <TableHead>{t('commercialAdmin.wallets.balance')}</TableHead>
                <TableHead>{t('commercialAdmin.wallets.inflight')}</TableHead>
                <TableHead>{t('commercialAdmin.wallets.recharged')}</TableHead>
                <TableHead>{t('commercialAdmin.wallets.consumed')}</TableHead>
                <TableHead>{t('commercialAdmin.wallets.inviteCode')}</TableHead>
                <TableHead>{t('commercialAdmin.common.actions')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              <QueryRows query={wallets} colSpan={7} count={items.length} empty={t('commercialAdmin.wallets.empty')}>
                {items.map((w) => (
                  <TableRow key={w.user_id}>
                    <TableCell className='text-xs'>
                      <div className='font-medium'>{w.user_email || t('commercialAdmin.common.userId', { id: w.user_id })}</div>
                      <div className='text-muted-foreground font-mono'>#{w.user_id}</div>
                    </TableCell>
                    <TableCell className={`font-mono text-xs font-semibold ${w.balance_micro < 0 ? 'text-destructive' : ''}`}>
                      {formatUSD(w.balance_micro, 4)}
                    </TableCell>
                    <TableCell className='font-mono text-xs'>{formatUSD(w.inflight_micro, 4)}</TableCell>
                    <TableCell className='font-mono text-xs'>{formatUSD(w.total_recharged_micro, 2)}</TableCell>
                    <TableCell className='font-mono text-xs'>{formatUSD(w.total_consumed_micro, 4)}</TableCell>
                    <TableCell className='font-mono text-xs'>{w.invite_code}</TableCell>
                    <TableCell>
                      <div className='flex gap-1'>
                        <Button size='sm' variant='outline' className='h-7 text-xs' onClick={() => setAdjustTarget(w)}>
                          {t('commercialAdmin.wallets.adjust')}
                        </Button>
                        <Button size='sm' variant='outline' className='h-7 text-xs' onClick={() => setManageTarget(w)}>
                          {t('commercialAdmin.wallets.manage')}
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </QueryRows>
            </TableBody>
          </Table>
        </div>
        <Pager page={page} total={wallets.data?.total ?? 0} onPage={setPage} />
      </CardContent>
      {adjustTarget && <AdjustDialog wallet={adjustTarget} onClose={() => setAdjustTarget(null)} />}
      {manageTarget && <UserDialog wallet={manageTarget} onClose={() => setManageTarget(null)} />}
    </Card>
  );
}

function RevokeAllButton() {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const signOut = useSignOut();
  const [open, setOpen] = useState(false);
  const revoke = useMutation({
    mutationFn: () => adminApi.revokeAllSessions(),
    // The Owner's own session is revoked too: leave before the next request fails with 401.
    onSuccess: () => signOut(),
    onError: (e) => {
      setOpen(false);
      toastError(e, t('commercialAdmin.wallets.revokeAll'));
    },
  });
  return (
    <>
      <Button size='sm' variant='outline' className='text-destructive h-9 gap-1.5' onClick={() => setOpen(true)}>
        <LogOut className='size-3.5' />
        {t('commercialAdmin.wallets.revokeAll')}
      </Button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={t('commercialAdmin.wallets.revokeAllTitle')}
        desc={t('commercialAdmin.wallets.revokeAllDesc')}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('commercialAdmin.wallets.revokeAll')}
        destructive
        isLoading={revoke.isPending}
        handleConfirm={() => revoke.mutate()}
      />
    </>
  );
}

function AdjustDialog({ wallet, onClose }: { wallet: CommercialWallet; onClose: () => void }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [delta, setDelta] = useState('');
  const [note, setNote] = useState('');
  const [adjustNo, setAdjustNo] = useState(newAdjustNo);
  // The last attempt got no answer: it may have been applied, and retrying the same amount will not apply it twice.
  const [unanswered, setUnanswered] = useState(false);
  const value = parseNumber(delta);
  const valid = value !== null && value !== 0 && Math.abs(value) <= 1_000_000;

  const adjust = useMutation({
    mutationFn: () => adminApi.adjustWallet(wallet.user_id, value ?? 0, note.trim(), adjustNo),
    onSuccess: () => {
      toast.success(t('commercialAdmin.wallets.adjusted'));
      refresh();
      onClose();
    },
    onError: (e) => {
      const { status } = errorInfo(e);
      setUnanswered(status === 0 || status >= 500);
      if (status === 0 || status >= 500) refresh();
      toastError(e, t('commercialAdmin.wallets.adjust'));
    },
  });

  return (
    <Dialog open onOpenChange={(v) => !v && !adjust.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t('commercialAdmin.wallets.adjustTitle', { user: wallet.user_email || `#${wallet.user_id}` })}</DialogTitle>
        </DialogHeader>
        <div className='space-y-4'>
          <FormField
            id='adjust-delta'
            label={t('commercialAdmin.wallets.delta')}
            hint={t('commercialAdmin.wallets.deltaHint', { balance: formatUSD(wallet.balance_micro, 4) })}
            error={delta && !valid ? t('commercialAdmin.wallets.deltaInvalid') : undefined}
          >
            <Input
              id='adjust-delta'
              inputMode='decimal'
              value={delta}
              aria-invalid={Boolean(delta) && !valid}
              onChange={(e) => {
                setDelta(e.target.value);
                // A different amount is a new adjustment, not a retry of the one that got no answer.
                if (parseNumber(e.target.value) !== value) {
                  setAdjustNo(newAdjustNo());
                  setUnanswered(false);
                }
              }}
            />
          </FormField>
          <FormField id='adjust-note' label={t('commercialAdmin.common.note')}>
            <Input id='adjust-note' value={note} onChange={(e) => setNote(e.target.value)} />
          </FormField>
          {unanswered && (
            <Alert>
              <AlertDescription>{t('commercialAdmin.wallets.adjustUnanswered')}</AlertDescription>
            </Alert>
          )}
        </div>
        <DialogFooter>
          <Button variant='outline' onClick={onClose}>
            {t('common.buttons.cancel')}
          </Button>
          <Button disabled={!valid || adjust.isPending} onClick={() => adjust.mutate()}>
            {adjust.isPending ? t('commercialAdmin.common.processing') : t('common.buttons.confirm')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
