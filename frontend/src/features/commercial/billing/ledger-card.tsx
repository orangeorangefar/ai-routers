// 职责: 钱包账变流水：按类型筛选、分页查看，并把当前筛选下的全部记录导出为 CSV。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/admin/hooks.ts
//   frontend/src/features/commercial/admin/utils.ts
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   类型要覆盖后端所有 entry_type（internal/commercial/models.go 等处的 LedgerType*），新增类型时同步文案。
//   CSV 导出直接调用后端流式接口 GET /admin/commercial/ledger/export，不含上游成本，并检测尾部 error,export incomplete 标记。
import { useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Download } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { commercialUserApi, formatUSD } from '../api';
import { downloadBlob } from '../admin/hooks';
import { reportExportIncomplete } from '../admin/utils';
import { formatDateTime } from '../dates';
import { errorMessage } from '../errors';
import { Pager, StatusRow } from './parts';

const LEDGER_TYPES = [
  'topup',
  'usage',
  'plan_purchase',
  'redeem',
  'welcome_bonus',
  'invite_rebate',
  'admin_adjust',
  'refund',
  'plan_refund',
  'rebate_reversal',
  'account_closure',
] as const;
const PAGE_SIZE = 20;

export function LedgerCard() {
  const { t, i18n } = useTranslation();
  const [type, setType] = useState('all');
  const [page, setPage] = useState(0);
  const [exporting, setExporting] = useState(false);
  const filter = type === 'all' ? '' : type;
  const query = useQuery({
    queryKey: ['commercial', 'ledger', filter, page],
    queryFn: () => commercialUserApi.listLedger(filter, PAGE_SIZE, page * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const items = query.data?.items ?? [];
  const typeLabel = (entryType: string) =>
    (LEDGER_TYPES as readonly string[]).includes(entryType) ? t(`commercial.billing.ledger.types.${entryType}`) : entryType;

  const exportCsv = async () => {
    setExporting(true);
    try {
      const { blob, filename } = await commercialUserApi.downloadLedger(filter);
      const tail = await blob.slice(Math.max(0, blob.size - 256)).text();
      if (reportExportIncomplete(tail)) {
        toast.error(t('commercial.billing.ledger.exportIncomplete'));
        return;
      }
      downloadBlob(blob, filename);
      toast.success(t('commercial.billing.ledger.exportedFile'));
    } catch (err) {
      toast.error(errorMessage(t, err));
    } finally {
      setExporting(false);
    }
  };

  return (
    <Card>
      <CardHeader className='flex flex-col justify-between gap-3 sm:flex-row sm:items-start'>
        <div className='space-y-1.5'>
          <CardTitle>{t('commercial.billing.ledger.title')}</CardTitle>
          <CardDescription>{t('commercial.billing.ledger.subtitle')}</CardDescription>
        </div>
        <div className='flex flex-wrap items-center gap-2'>
          <Select
            value={type}
            onValueChange={(v) => {
              setType(v);
              setPage(0);
            }}
          >
            <SelectTrigger size='sm' className='w-40' aria-label={t('commercial.billing.ledger.type')}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value='all'>{t('commercial.billing.ledger.allTypes')}</SelectItem>
              {LEDGER_TYPES.map((tp) => (
                <SelectItem key={tp} value={tp}>
                  {t(`commercial.billing.ledger.types.${tp}`)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Button size='sm' variant='outline' className='gap-1.5' disabled={exporting || !items.length} onClick={exportCsv}>
            <Download className='size-3.5' />
            {exporting ? t('commercial.billing.ledger.exporting') : t('commercial.billing.ledger.exportCsv')}
          </Button>
        </div>
      </CardHeader>
      <CardContent>
        <div className='overflow-x-auto rounded-md border'>
          <table className='w-full min-w-[720px] text-left text-sm'>
            <thead className='bg-muted/50 border-b text-xs'>
              <tr>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.ledger.time')}</th>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.ledger.type')}</th>
                <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.ledger.delta')}</th>
                <th className='px-3 py-2.5 text-right font-medium'>{t('commercial.billing.ledger.balanceAfter')}</th>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.ledger.modelOrRef')}</th>
                <th className='px-3 py-2.5 font-medium'>{t('commercial.billing.ledger.note')}</th>
              </tr>
            </thead>
            <tbody className='divide-y'>
              <StatusRow query={query} colSpan={6} isEmpty={!items.length} emptyText={t('commercial.billing.ledger.empty')} />
              {items.map((item) => (
                <tr key={item.id} data-testid='ledger-row'>
                  <td className='text-muted-foreground px-3 py-2.5 text-xs whitespace-nowrap'>{formatDateTime(item.created_at, i18n.language)}</td>
                  <td className='px-3 py-2.5 text-xs whitespace-nowrap'>{typeLabel(item.entry_type)}</td>
                  <td
                    className={`px-3 py-2.5 text-right font-mono text-xs font-medium tabular-nums ${
                      item.delta_micro > 0 ? 'text-emerald-600 dark:text-emerald-400' : ''
                    }`}
                  >
                    {item.delta_micro > 0 ? '+' : ''}
                    {formatUSD(item.delta_micro, 4)}
                  </td>
                  <td className='px-3 py-2.5 text-right font-mono text-xs tabular-nums'>{formatUSD(item.balance_after_micro, 4)}</td>
                  <td className='max-w-48 truncate px-3 py-2.5 font-mono text-xs' title={item.model_id || item.ref_id}>
                    {item.model_id || item.ref_id || '—'}
                  </td>
                  <td className='text-muted-foreground max-w-xs truncate px-3 py-2.5 text-xs' title={item.note}>
                    {item.note || '—'}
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
