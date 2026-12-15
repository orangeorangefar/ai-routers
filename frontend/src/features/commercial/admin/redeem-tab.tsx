// 职责: 兑换码管理：批量生成（数量、前缀、面额、次数、有效期、批次标签）、复制本批全部码、列表分页与删除确认。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/shared.tsx
//   internal/commercial/handlers_redeem.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
import { useState } from 'react';
import { keepPreviousData, useMutation, useQuery } from '@tanstack/react-query';
import { Copy, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { copyTextToClipboard } from '@/lib/clipboard';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { formatUSD, type RedeemCode } from '../api';
import { CopyIconButton } from '../billing/parts';
import { adminApi } from './admin-api';
import { formatTime, useAdminErrors, useRefreshAdmin } from './hooks';
import { FormField, PAGE_SIZE, Pager, QueryRows } from './shared';
import { redeemPayload, type RedeemForm } from './utils';

type Field = keyof RedeemForm;
const FIELDS: Field[] = ['count', 'prefix', 'value_usd', 'max_uses', 'expires_in_days', 'batch_label'];
const NUMERIC: Field[] = ['count', 'value_usd', 'max_uses', 'expires_in_days'];

export function RedeemTab() {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [page, setPage] = useState(0);
  const [form, setForm] = useState<RedeemForm>({
    count: '10',
    prefix: 'RDM-',
    value_usd: '5',
    max_uses: '1',
    expires_in_days: '90',
    batch_label: 'promo',
  });
  const [lastBatch, setLastBatch] = useState<string[]>([]);
  const [toDelete, setToDelete] = useState<RedeemCode | null>(null);
  const [showInvalid, setShowInvalid] = useState(false);
  const checked = redeemPayload(form);
  const invalid = showInvalid && 'invalid' in checked ? checked.invalid : null;

  const codes = useQuery({
    queryKey: ['commercial-admin', 'redeem-codes', page],
    queryFn: () => adminApi.listRedeemCodes(PAGE_SIZE, page * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const items = codes.data?.items ?? [];

  const generate = useMutation({
    mutationFn: adminApi.batchCreateRedeemCodes,
    onSuccess: (res) => {
      setLastBatch(res.items.map((c) => c.code));
      toast.success(t('commercialAdmin.redeem.generated', { count: res.items.length }));
      refresh();
    },
    onError: (e) => toastError(e, t('commercialAdmin.redeem.generate')),
  });
  const remove = useMutation({
    mutationFn: (id: number) => adminApi.deleteRedeemCode(id),
    onSuccess: () => {
      setToDelete(null);
      toast.success(t('commercialAdmin.redeem.deleted'));
      refresh();
    },
    onError: (e) => {
      setToDelete(null);
      toastError(e, t('common.buttons.delete'));
    },
  });

  return (
    <div className='space-y-6'>
      <Card>
        <CardHeader>
          <CardTitle>{t('commercialAdmin.redeem.generateTitle')}</CardTitle>
        </CardHeader>
        <CardContent className='grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-6'>
          {FIELDS.map((key) => (
            <FormField
              key={key}
              id={`redeem-${key}`}
              label={t(`commercialAdmin.redeem.fields.${key}`)}
              error={invalid === key ? t(`commercialAdmin.redeem.invalid.${key}`) : undefined}
            >
              <Input
                id={`redeem-${key}`}
                inputMode={NUMERIC.includes(key) ? 'decimal' : undefined}
                value={form[key]}
                aria-invalid={invalid === key}
                onChange={(e) => setForm((f) => ({ ...f, [key]: e.target.value }))}
              />
            </FormField>
          ))}
          <p className='text-muted-foreground col-span-2 text-xs sm:col-span-3 lg:col-span-6'>{t('commercialAdmin.redeem.hint')}</p>
          <div className='col-span-2 flex flex-wrap items-center gap-2 sm:col-span-3 lg:col-span-6'>
            <Button
              disabled={generate.isPending}
              onClick={() => {
                if ('payload' in checked) generate.mutate(checked.payload);
                else {
                  setShowInvalid(true);
                  document.getElementById(`redeem-${checked.invalid}`)?.focus();
                }
              }}
            >
              {generate.isPending ? t('commercialAdmin.common.processing') : t('commercialAdmin.redeem.generate')}
            </Button>
            {lastBatch.length > 0 && (
              <Button
                variant='outline'
                className='gap-1.5'
                onClick={() =>
                  copyTextToClipboard(lastBatch.join('\n')).then(
                    () => toast.success(t('commercialAdmin.redeem.batchCopied', { count: lastBatch.length })),
                    () => toast.error(t('commercialAdmin.common.copyFailed'))
                  )
                }
              >
                <Copy className='size-3.5' />
                {t('commercialAdmin.redeem.copyBatch', { count: lastBatch.length })}
              </Button>
            )}
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardContent>
          <div className='overflow-x-auto rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t('commercialAdmin.redeem.code')}</TableHead>
                  <TableHead>{t('commercialAdmin.redeem.value')}</TableHead>
                  <TableHead>{t('commercialAdmin.redeem.usage')}</TableHead>
                  <TableHead>{t('commercialAdmin.redeem.expires')}</TableHead>
                  <TableHead>{t('commercialAdmin.redeem.fields.batch_label')}</TableHead>
                  <TableHead>{t('commercialAdmin.common.actions')}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                <QueryRows query={codes} colSpan={6} count={items.length} empty={t('commercialAdmin.redeem.empty')}>
                  {items.map((rc) => (
                    <TableRow key={rc.id}>
                      <TableCell className='font-mono text-xs font-semibold'>{rc.code}</TableCell>
                      <TableCell className='font-mono text-xs'>{formatUSD(rc.value_micro, 2)}</TableCell>
                      <TableCell className='font-mono text-xs'>
                        {rc.used_count} / {rc.max_uses}
                      </TableCell>
                      <TableCell className='text-muted-foreground font-mono text-xs'>
                        {rc.expires_at ? formatTime(rc.expires_at) : t('commercialAdmin.redeem.never')}
                      </TableCell>
                      <TableCell className='text-xs'>{rc.batch_label || '-'}</TableCell>
                      <TableCell>
                        <div className='flex'>
                          <CopyIconButton text={rc.code} label={t('commercialAdmin.common.copy')} />
                          <Button
                            size='icon'
                            variant='ghost'
                            className='size-8'
                            aria-label={t('common.buttons.delete')}
                            title={t('common.buttons.delete')}
                            onClick={() => setToDelete(rc)}
                          >
                            <Trash2 className='text-destructive size-3.5' />
                          </Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  ))}
                </QueryRows>
              </TableBody>
            </Table>
          </div>
          <Pager page={page} total={codes.data?.total ?? 0} onPage={setPage} />
        </CardContent>
      </Card>

      <ConfirmDialog
        open={toDelete !== null}
        onOpenChange={(v) => !v && setToDelete(null)}
        title={t('commercialAdmin.redeem.deleteTitle')}
        desc={t('commercialAdmin.redeem.deleteDesc', { code: toDelete?.code ?? '' })}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('common.buttons.delete')}
        destructive
        isLoading={remove.isPending}
        handleConfirm={() => toDelete && remove.mutate(toDelete.id)}
      />
    </div>
  );
}
