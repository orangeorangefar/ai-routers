// 职责: 显示单个请求的零售扣费；查不到扣费时不显示金额，提示用户去账单页查看；扣费查询失败时单独提示并可重试。
// 关联文件:
//   frontend/src/features/requests/data/retail-charges.ts
//   frontend/src/features/requests/components/requests-columns.tsx
//   frontend/src/features/requests/components/request-detail-content.tsx
//   frontend/src/locales/en/requests.json
//   frontend/src/locales/zh-CN/requests.json
// 遵循的 Rules:
//   .agents/rules/frontend-i18n.md
// 注意事项:
//   扣费金额是微美元（micro-USD），币种固定为 USD，不跟随系统设置的显示币种。
//   查询失败不能显示成「没有找到扣费记录」：那会让用户以为这些请求没扣费。
import { Link } from '@tanstack/react-router';
import { AlertTriangle } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import type { RetailCharge } from '../data/retail-charges';

interface RetailChargeProps {
  charge?: RetailCharge;
  loading?: boolean;
  /** The charge lookup failed: the charge is unknown, not missing. */
  failed?: boolean;
  onRetry?: () => void;
}

export function RetailChargeValue({ charge, loading = false, failed = false, onRetry }: RetailChargeProps) {
  const { t, i18n } = useTranslation();

  if (loading) {
    return <span className='text-muted-foreground font-mono text-xs'>…</span>;
  }
  if (failed && !charge) {
    const label = t('requests.retailCharge.loadFailedRetry');
    return (
      <Tooltip>
        <TooltipTrigger asChild>
          <Button variant='ghost' size='icon' className='text-destructive size-6' aria-label={label} onClick={onRetry}>
            <AlertTriangle className='size-3.5' />
          </Button>
        </TooltipTrigger>
        <TooltipContent>{label}</TooltipContent>
      </Tooltip>
    );
  }
  if (!charge) {
    return (
      <Tooltip>
        <TooltipTrigger asChild>
          <span className='text-muted-foreground font-mono text-xs' tabIndex={0}>
            -
          </span>
        </TooltipTrigger>
        <TooltipContent>{t('requests.retailCharge.notFound')}</TooltipContent>
      </Tooltip>
    );
  }

  return (
    <span className='font-mono text-xs font-medium' title={charge.estimated ? t('requests.retailCharge.estimatedHint') : undefined}>
      {t('currencies.format', {
        val: charge.micro / 1_000_000,
        currency: 'USD',
        locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US',
        minimumFractionDigits: 6,
      })}
      {charge.estimated && <span className='text-muted-foreground ml-1 font-sans'>{t('requests.retailCharge.estimatedBadge')}</span>}
    </span>
  );
}

// Detail-page row: the charge, or a pointer to the billing page when none was found.
export function RetailChargeSummary({ charge, loading = false, failed = false, onRetry }: RetailChargeProps) {
  const { t } = useTranslation();

  return (
    <div className='bg-muted/30 mt-2 flex flex-wrap items-center justify-between gap-2 rounded-lg border px-2.5 py-2'>
      <span className='text-muted-foreground text-xs font-medium'>{t('requests.retailCharge.title')}</span>
      {charge || loading ? (
        <RetailChargeValue charge={charge} loading={loading} />
      ) : failed ? (
        <span role='alert' className='text-destructive flex items-center gap-2 text-xs'>
          {t('requests.retailCharge.loadFailed')}
          <Button variant='outline' size='sm' className='h-6 px-2 text-xs' onClick={onRetry}>
            {t('common.buttons.retry')}
          </Button>
        </span>
      ) : (
        <span className='text-muted-foreground text-xs'>
          {t('requests.retailCharge.notFound')}{' '}
          <Link to='/billing' className='text-foreground font-medium underline underline-offset-2'>
            {t('requests.retailCharge.openBilling')}
          </Link>
        </span>
      )}
    </div>
  );
}
