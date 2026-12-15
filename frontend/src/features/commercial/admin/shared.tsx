// 职责: 运营后台各标签页共用的小组件：分页、表格与区块的加载/错误/空状态、状态徽章、表单项、复制按钮、JSON 与 Markdown 预览。
// 关联文件:
//   frontend/src/features/commercial/admin/hooks.ts
//   frontend/src/lib/clipboard.ts
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 遵循的 Rules:
//   .agents/rules/frontend-ui.md
// 注意事项:
//   Markdown 预览开启 skipHtml：公告和法律文档只按 Markdown 渲染，原始 HTML 一律丢弃，链接在新窗口打开。
import type { ReactNode } from 'react';
import Markdown, { type Components } from 'react-markdown';
import { Copy } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { copyTextToClipboard } from '@/lib/clipboard';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Label } from '@/components/ui/label';
import { Skeleton } from '@/components/ui/skeleton';
import { TableCell, TableRow } from '@/components/ui/table';
import { useAdminErrors } from './hooks';

export const PAGE_SIZE = 20;

interface QueryLike {
  isPending: boolean;
  isError: boolean;
  error: unknown;
  refetch: () => unknown;
}

function ErrorMessage({ query }: { query: QueryLike }) {
  const { t } = useTranslation();
  const { describe } = useAdminErrors();
  const { title, detail } = describe(query.error);
  return (
    // Left-aligned on phones: a wide table scrolls sideways and its centre is off screen.
    <div className='space-y-2 py-6 text-left sm:text-center'>
      <p className='text-destructive text-sm font-medium'>{title}</p>
      {detail && <p className='text-muted-foreground text-xs break-words'>{detail}</p>}
      <Button size='sm' variant='outline' onClick={() => void query.refetch()}>
        {t('common.buttons.retry')}
      </Button>
    </div>
  );
}

/** Table body rows for a query: skeletons while loading, the error with a retry, the empty text, or the rows. */
export function QueryRows({ query, colSpan, count, empty, children }: { query: QueryLike; colSpan: number; count: number; empty: string; children: ReactNode }) {
  if (query.isPending) {
    return [0, 1, 2].map((i) => (
      <TableRow key={i}>
        <TableCell colSpan={colSpan}>
          <Skeleton className='h-5 w-full' />
        </TableCell>
      </TableRow>
    ));
  }
  if (query.isError) {
    return (
      <TableRow>
        <TableCell colSpan={colSpan} className='whitespace-normal'>
          <ErrorMessage query={query} />
        </TableCell>
      </TableRow>
    );
  }
  if (count === 0) {
    return (
      <TableRow>
        <TableCell colSpan={colSpan} className='text-muted-foreground py-8 text-left whitespace-normal sm:text-center'>
          {empty}
        </TableCell>
      </TableRow>
    );
  }
  return children;
}

/** The same states for content that is not a table. */
export function QueryBlock({ query, count, empty, children }: { query: QueryLike; count: number; empty: string; children: ReactNode }) {
  if (query.isPending) return <Skeleton className='h-32 w-full' />;
  if (query.isError) return <ErrorMessage query={query} />;
  if (count === 0) return <p className='text-muted-foreground py-8 text-center text-sm'>{empty}</p>;
  return children;
}

export function Pager({ page, total, onPage }: { page: number; total: number; onPage: (page: number) => void }) {
  const { t } = useTranslation();
  if (total <= PAGE_SIZE && page === 0) return null;
  return (
    <div className='mt-3 flex flex-wrap items-center justify-between gap-2 text-xs'>
      <span className='text-muted-foreground font-mono tabular-nums'>
        {t('commercialAdmin.pager.showing', {
          from: Math.min(page * PAGE_SIZE + 1, total),
          to: Math.min((page + 1) * PAGE_SIZE, total),
          total,
        })}
      </span>
      <div className='flex gap-2'>
        <Button size='sm' variant='outline' className='h-7 text-xs' disabled={page === 0} onClick={() => onPage(Math.max(0, page - 1))}>
          {t('commercialAdmin.pager.prev')}
        </Button>
        <Button size='sm' variant='outline' className='h-7 text-xs' disabled={(page + 1) * PAGE_SIZE >= total} onClick={() => onPage(page + 1)}>
          {t('commercialAdmin.pager.next')}
        </Button>
      </div>
    </div>
  );
}

const STATUS_TONE: Record<string, 'default' | 'secondary' | 'destructive' | 'outline'> = {
  paid: 'default',
  succeeded: 'default',
  credited: 'default',
  already_paid: 'default',
  refunded: 'secondary',
  partially_refunded: 'secondary',
  pending: 'secondary',
  refund_pending: 'secondary',
  warning: 'secondary',
  failed: 'destructive',
  refund_failed: 'destructive',
  rejected: 'destructive',
  error: 'destructive',
  dispute: 'destructive',
  critical: 'destructive',
  block: 'destructive',
};

export function StatusBadge({ status }: { status: string }) {
  const { t } = useTranslation();
  return <Badge variant={STATUS_TONE[status] ?? 'outline'}>{t(`commercialAdmin.status.${status}`, { defaultValue: status })}</Badge>;
}

export function FormField({
  id,
  label,
  hint,
  error,
  className,
  children,
}: {
  id: string;
  label: ReactNode;
  hint?: ReactNode;
  error?: string;
  className?: string;
  children: ReactNode;
}) {
  return (
    <div className={cn('min-w-0 space-y-1.5', className)}>
      <Label htmlFor={id}>{label}</Label>
      {children}
      {error ? <p className='text-destructive text-xs break-words'>{error}</p> : hint ? <p className='text-muted-foreground text-xs'>{hint}</p> : null}
    </div>
  );
}

export function CopyButton({ text, label }: { text: string; label: string }) {
  const { t } = useTranslation();
  return (
    <Button
      size='icon'
      variant='ghost'
      className='size-8'
      aria-label={label}
      title={label}
      onClick={() =>
        copyTextToClipboard(text).then(
          () => toast.success(t('commercialAdmin.common.copied')),
          () => toast.error(t('commercialAdmin.common.copyFailed'))
        )
      }
    >
      <Copy className='size-3.5' />
    </Button>
  );
}

export function JsonBlock({ value }: { value: unknown }) {
  return (
    <pre className='bg-muted max-h-72 overflow-auto rounded-md p-3 font-mono text-xs break-all whitespace-pre-wrap'>
      {JSON.stringify(value ?? null, null, 2)}
    </pre>
  );
}

const markdownComponents: Components = {
  a: ({ href, children }) => (
    <a href={href} target='_blank' rel='noopener noreferrer'>
      {children}
    </a>
  ),
};

export function MarkdownPreview({ text, className }: { text: string; className?: string }) {
  return (
    <div
      className={cn(
        'text-sm leading-relaxed break-words [&_a]:text-blue-600 [&_a]:underline dark:[&_a]:text-blue-400 [&_blockquote]:border-l-2 [&_blockquote]:pl-3 [&_code]:bg-muted [&_code]:rounded [&_code]:px-1 [&_h1]:text-xl [&_h1]:font-semibold [&_h2]:text-lg [&_h2]:font-semibold [&_h3]:font-semibold [&_ol]:list-decimal [&_ol]:pl-5 [&_pre]:overflow-x-auto [&_ul]:list-disc [&_ul]:pl-5 [&>*+*]:mt-3',
        className
      )}
    >
      <Markdown skipHtml components={markdownComponents}>
        {text}
      </Markdown>
    </div>
  );
}
