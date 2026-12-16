// 职责: 计费页各表格共用的小部件：分页条、加载失败提示、加载中/失败/为空时代替数据的表格行，以及复制按钮。
// 关联文件:
//   frontend/src/features/commercial/errors.ts
//   frontend/src/hooks/use-copy-to-clipboard.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   加载中与加载失败不能显示成“暂无记录”或 $0，否则用户会把故障当成真实数据。
import { Check, Copy } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Skeleton } from '@/components/ui/skeleton';
import type { OrderStatus } from '../api';
import { errorMessage } from '../errors';

export function Pager({ page, pageSize, total, onPage }: { page: number; pageSize: number; total: number; onPage: (page: number) => void }) {
  const { t } = useTranslation();
  if (total <= pageSize) return null;
  return (
    <div className='mt-3 flex flex-wrap items-center justify-between gap-2 text-xs'>
      <span className='text-muted-foreground tabular-nums'>
        {t('commercial.billing.pagination.showing', {
          from: page * pageSize + 1,
          to: Math.min((page + 1) * pageSize, total),
          total,
        })}
      </span>
      <div className='flex gap-2'>
        <Button size='sm' variant='outline' className='h-7 text-xs' disabled={page === 0} onClick={() => onPage(page - 1)}>
          {t('commercial.billing.pagination.prev')}
        </Button>
        <Button size='sm' variant='outline' className='h-7 text-xs' disabled={(page + 1) * pageSize >= total} onClick={() => onPage(page + 1)}>
          {t('commercial.billing.pagination.next')}
        </Button>
      </div>
    </div>
  );
}

export function LoadError({ error, onRetry }: { error: unknown; onRetry: () => unknown }) {
  const { t } = useTranslation();
  return (
    <Alert variant='destructive'>
      <AlertDescription className='flex flex-wrap items-center justify-between gap-2'>
        <span>
          {t('commercial.billing.loadFailed')} {errorMessage(t, error)}
        </span>
        <Button size='sm' variant='outline' onClick={() => onRetry()}>
          {t('common.buttons.retry')}
        </Button>
      </AlertDescription>
    </Alert>
  );
}

interface QueryState {
  isPending: boolean;
  isError: boolean;
  error: unknown;
  refetch: () => unknown;
}

/** The row a table shows in place of data while loading, after a failed load, or when there is none. */
export function StatusRow({ query, colSpan, isEmpty, emptyText }: { query: QueryState; colSpan: number; isEmpty: boolean; emptyText: string }) {
  if (query.isPending) {
    return (
      <tr>
        <td colSpan={colSpan} className='space-y-2 px-3 py-3' aria-busy='true'>
          <Skeleton className='h-5 w-full' />
          <Skeleton className='h-5 w-full' />
          <Skeleton className='h-5 w-2/3' />
        </td>
      </tr>
    );
  }
  if (!isEmpty) return null;
  return (
    <tr>
      <td colSpan={colSpan} className={query.isError ? 'px-3 py-4' : 'text-muted-foreground px-3 py-8 text-center'}>
        {query.isError ? <LoadError error={query.error} onRetry={query.refetch} /> : emptyText}
      </td>
    </tr>
  );
}

export function CopyIconButton({ text, label }: { text: string; label: string }) {
  const { isCopied, handleCopy } = useCopyToClipboard({ text });
  return (
    <Button type='button' variant='ghost' size='icon' className='size-7 shrink-0' aria-label={label} title={label} onClick={handleCopy}>
      {isCopied ? <Check className='size-3.5' /> : <Copy className='size-3.5' />}
    </Button>
  );
}

const STATUS_VARIANT: Record<OrderStatus, 'default' | 'secondary' | 'destructive' | 'outline'> = {
  pending: 'secondary',
  paid: 'default',
  expired: 'outline',
  cancelled: 'outline',
  failed: 'destructive',
  refunded: 'outline',
  partially_refunded: 'outline',
};

export function OrderStatusBadge({ status }: { status: OrderStatus }) {
  const { t } = useTranslation();
  return (
    <Badge variant={STATUS_VARIANT[status] ?? 'outline'} data-testid='order-status'>
      {t(`commercial.billing.orders.statuses.${status}`)}
    </Badge>
  );
}
