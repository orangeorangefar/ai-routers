// 职责: 官网用的复制按钮：经 useCopyToClipboard（剪贴板 API 不可用时降级）复制，成功才提示并短暂显示对勾。
// 关联文件:
//   frontend/src/hooks/use-copy-to-clipboard.ts
//   frontend/src/features/commercial/portal/index.tsx
//   frontend/src/features/commercial/portal/pricing-section.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
import type { ReactNode } from 'react';
import { Check, Copy } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard';

export function CopyTextButton({ text, children, className, label }: { text: string; children?: ReactNode; className?: string; label?: string }) {
  const { t } = useTranslation();
  const { isCopied, handleCopy } = useCopyToClipboard({ text, copyMessage: t('commercial.portal.docs.copied') });
  return (
    <button
      type='button'
      onClick={() => void handleCopy()}
      aria-label={label}
      className={cn('inline-flex items-center gap-1.5 rounded-md transition-colors', className)}
    >
      {children ?? t('commercial.portal.docs.copy')}
      {isCopied ? <Check className='size-3.5 shrink-0 text-emerald-500' /> : <Copy className='size-3.5 shrink-0 opacity-60' />}
    </button>
  );
}
