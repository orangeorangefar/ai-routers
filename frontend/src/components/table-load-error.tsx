// 职责: 列表加载失败且没有可显示的数据时，代替表格显示失败提示和重试按钮。
// 关联文件:
//   frontend/src/lib/query-load.ts
//   frontend/src/features/requests/components/requests-table.tsx
//   frontend/src/features/traces/components/traces-table.tsx
//   frontend/src/features/threads/components/threads-table.tsx
//   frontend/src/locales/en/base.json
//   frontend/src/locales/zh-CN/base.json
import { AlertCircle, RefreshCw } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { Button } from '@/components/ui/button';

interface TableLoadErrorProps {
  onRetry: () => void;
  // A request is in flight (an automatic retry or the user's); the button waits for it.
  retrying: boolean;
  className?: string;
}

export function TableLoadError({ onRetry, retrying, className }: TableLoadErrorProps) {
  const { t } = useTranslation();

  return (
    <div
      role='alert'
      data-testid='table-load-error'
      className={cn(
        'shadow-soft flex flex-1 flex-col items-center justify-center gap-4 rounded-2xl border border-[var(--table-border)] bg-[var(--table-background)] px-6 py-12 text-center',
        className
      )}
    >
      <div className='bg-destructive/10 text-destructive flex h-10 w-10 items-center justify-center rounded-full'>
        <AlertCircle className='h-5 w-5' aria-hidden='true' />
      </div>
      <p className='text-sm font-medium'>{t('common.errors.loadFailed')}</p>
      <Button variant='outline' size='sm' className='h-8' onClick={() => onRetry()} disabled={retrying}>
        <RefreshCw className={cn('mr-2 h-4 w-4', retrying && 'animate-spin')} aria-hidden='true' />
        {t('common.buttons.retry')}
      </Button>
    </div>
  );
}
