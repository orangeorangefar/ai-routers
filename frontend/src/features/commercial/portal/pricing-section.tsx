// 职责: 官网模型价格区：费用估算器与可筛选的模型价格表（暂未定价、多渠道最高价、按次价、价格来源），含加载、出错与空状态。
// 关联文件:
//   frontend/src/features/commercial/portal/index.tsx
//   frontend/src/features/commercial/portal/prices.ts
//   frontend/src/features/commercial/api.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   priced=false 的模型调用会被拒绝（403 model_not_priced）：只标「暂未定价」，不回退到参考价，也不进估算器。
//   多渠道的模型列出的是各渠道最高价，实际按请求所走的渠道计费。
//   人民币只是按运营方设置的汇率换算展示，账户按美元计费。
import { useMemo, useState } from 'react';
import type { UseQueryResult } from '@tanstack/react-query';
import { Calculator, Search } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { usePublicBrand } from '@/config/brand';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import type { PublicModelPricing, PublicPricing } from '../api';
import { errorMessage } from '../errors';
import { CopyTextButton } from './copy-text-button';
import { type DisplayCurrency, estimateCost, formatAmount, formatContext, formatRate, type Workload } from './prices';

type Capability = 'all' | 'reasoning' | 'vision' | 'tools';

const NO_MODELS: PublicModelPricing[] = [];

const SLIDERS = [
  { key: 'inputTokens', label: 'commercial.portal.calculator.inputTokens', min: 100, max: 64000, step: 100, suffix: '' },
  { key: 'outputTokens', label: 'commercial.portal.calculator.outputTokens', min: 100, max: 16000, step: 100, suffix: '' },
  { key: 'requestsPerDay', label: 'commercial.portal.calculator.requestsPerDay', min: 10, max: 20000, step: 10, suffix: '' },
  { key: 'cacheHitPct', label: 'commercial.portal.calculator.cacheHit', min: 0, max: 90, step: 5, suffix: '%' },
] as const;

function Pill({ active, onClick, children, className }: { active: boolean; onClick: () => void; children: React.ReactNode; className?: string }) {
  return (
    <button
      type='button'
      onClick={onClick}
      aria-pressed={active}
      className={cn(
        'rounded-full border px-3 py-1 text-xs font-medium transition-colors',
        active ? 'border-foreground bg-foreground text-background' : 'border-border bg-card text-muted-foreground hover:text-foreground',
        className
      )}
    >
      {children}
    </button>
  );
}

function CostEstimator({ models, currency, cnyPerUsd }: { models: PublicModelPricing[]; currency: DisplayCurrency; cnyPerUsd: number }) {
  const { t } = useTranslation();
  const rated = useMemo(() => models.filter((m) => m.priced && (m.input_per_1m_usd > 0 || m.output_per_1m_usd > 0)), [models]);
  const [modelId, setModelId] = useState('');
  const [workload, setWorkload] = useState<Workload>({ inputTokens: 4000, outputTokens: 1000, requestsPerDay: 500, cacheHitPct: 0 });
  const model = rated.find((m) => m.model_id === modelId) ?? rated[0];
  if (!model) return null;
  const cost = estimateCost(model, workload);
  const other: DisplayCurrency = currency === 'USD' ? 'CNY' : 'USD';

  return (
    <div className='border-border bg-card mb-12 rounded-xl border p-5 shadow-xs sm:p-8' data-testid='cost-estimator'>
      <div className='text-muted-foreground flex items-center gap-2 font-mono text-xs tracking-wider uppercase'>
        <Calculator className='size-3.5' />
        {t('commercial.portal.calculator.eyebrow')}
      </div>
      <h3 className='mt-2 text-2xl font-semibold tracking-tight'>{t('commercial.portal.calculator.title')}</h3>

      <div className='mt-6 grid gap-6 lg:grid-cols-12'>
        <div className='grid gap-5 sm:grid-cols-2 lg:col-span-8'>
          <div className='space-y-1.5 sm:col-span-2'>
            <label htmlFor='calc-model' className='text-sm font-medium'>
              {t('commercial.portal.calculator.modelLabel')}
            </label>
            <select
              id='calc-model'
              value={model.model_id}
              onChange={(e) => setModelId(e.target.value)}
              className='border-input bg-background text-foreground focus-visible:ring-ring/50 h-10 w-full rounded-md border px-3 font-mono text-sm outline-none focus-visible:ring-[3px]'
            >
              {rated.map((m) => (
                <option key={m.model_id} value={m.model_id}>
                  {t('commercial.portal.calculator.optionRate', {
                    model: m.model_id,
                    inRate: formatRate(m.input_per_1m_usd, currency, cnyPerUsd),
                    outRate: formatRate(m.output_per_1m_usd, currency, cnyPerUsd),
                  })}
                </option>
              ))}
            </select>
          </div>
          {SLIDERS.map((s) => (
            <div key={s.key} className='space-y-1.5'>
              <div className='flex justify-between gap-2 text-sm'>
                <label htmlFor={`calc-${s.key}`}>{t(s.label)}</label>
                <span className='font-mono tabular-nums'>
                  {workload[s.key].toLocaleString()}
                  {s.suffix}
                </span>
              </div>
              <input
                id={`calc-${s.key}`}
                type='range'
                min={s.min}
                max={s.max}
                step={s.step}
                value={workload[s.key]}
                onChange={(e) => setWorkload((w) => ({ ...w, [s.key]: Number(e.target.value) }))}
                className='accent-foreground h-6 w-full cursor-pointer'
              />
            </div>
          ))}
        </div>

        <div className='border-border bg-background flex flex-col gap-4 rounded-lg border p-5 lg:col-span-4'>
          <div>
            <div className='text-muted-foreground text-xs'>{t('commercial.portal.calculator.perRequest')}</div>
            <div className='mt-1 font-mono text-2xl font-semibold tabular-nums'>{formatAmount(cost.perRequest, currency, cnyPerUsd, 5)}</div>
          </div>
          <div className='border-border border-t pt-4'>
            <div className='text-muted-foreground text-xs'>{t('commercial.portal.calculator.monthlyCost')}</div>
            <div className='mt-1 font-mono text-3xl font-semibold tracking-tight tabular-nums' data-testid='estimate-30d'>
              {formatAmount(cost.per30Days, currency, cnyPerUsd)}
            </div>
            {cnyPerUsd > 0 && (
              <div className='text-muted-foreground mt-1 font-mono text-xs tabular-nums'>
                ≈ {formatAmount(cost.per30Days, other, cnyPerUsd)}
              </div>
            )}
          </div>
          <p className='text-muted-foreground mt-auto text-xs leading-5'>{t('commercial.portal.calculator.note')}</p>
        </div>
      </div>
    </div>
  );
}

function ModelRow({ m, currency, cnyPerUsd }: { m: PublicModelPricing; currency: DisplayCurrency; cnyPerUsd: number }) {
  const { t } = useTranslation();
  const rate = (usd: number) => formatRate(usd, currency, cnyPerUsd);
  const source =
    m.price_source === 'channel'
      ? t('commercial.portal.pricing.sourceChannel')
      : m.price_source === 'model_library'
        ? t('commercial.portal.pricing.sourceLibrary')
        : undefined;
  const cell = 'px-4 py-3 align-top font-mono text-xs tabular-nums whitespace-nowrap';
  return (
    <tr className='hover:bg-secondary/50 transition-colors'>
      <td className='min-w-48 px-4 py-3 align-top'>
        <CopyTextButton
          text={m.model_id}
          label={t('commercial.portal.pricing.copyModel', { model: m.model_id })}
          className='text-left font-mono text-xs font-medium break-words hover:underline'
        >
          {m.model_id}
        </CopyTextButton>
        {m.name && m.name !== m.model_id && <div className='text-muted-foreground mt-0.5 text-xs'>{m.name}</div>}
        {m.priced && m.highest_of_channels && (
          <div className='text-muted-foreground mt-0.5 text-[11px]' title={t('commercial.portal.pricing.highestHint')}>
            {t('commercial.portal.pricing.highest')}
          </div>
        )}
      </td>
      <td className='px-4 py-3 align-top text-xs'>{m.developer || '—'}</td>
      {m.priced ? (
        <>
          <td className={cell} title={source}>
            {rate(m.input_per_1m_usd)}
          </td>
          <td className={cell} title={source}>
            {rate(m.output_per_1m_usd)}
          </td>
          <td className={cell} title={source}>
            {rate(m.cache_read_per_1m_usd)}
          </td>
          <td className={cell} title={source}>
            {rate(m.per_request_usd)}
          </td>
        </>
      ) : (
        <td colSpan={4} className='px-4 py-3 align-top'>
          <Badge variant='outline' className='mr-2'>
            {t('commercial.portal.pricing.unpriced')}
          </Badge>
          <span className='text-muted-foreground text-xs'>{t('commercial.portal.pricing.unpricedHint')}</span>
        </td>
      )}
      <td className={cell}>{formatContext(m.context_window)}</td>
      <td className='px-4 py-3 align-top'>
        <div className='flex min-w-max gap-1'>
          {m.reasoning && (
            <Badge variant='secondary' className='text-[10px]'>
              {t('commercial.portal.pricing.filterReasoning')}
            </Badge>
          )}
          {m.vision && (
            <Badge variant='secondary' className='text-[10px]'>
              {t('commercial.portal.pricing.filterVision')}
            </Badge>
          )}
          {m.tool_call && (
            <Badge variant='secondary' className='text-[10px]'>
              {t('commercial.portal.pricing.filterTools')}
            </Badge>
          )}
        </div>
      </td>
    </tr>
  );
}

export function PricingSection({ pricing }: { pricing: UseQueryResult<PublicPricing> }) {
  const { t } = useTranslation();
  const { brand } = usePublicBrand();
  const [selectedCurrency, setCurrency] = useState<DisplayCurrency | null>(null);
  const [search, setSearch] = useState('');
  const [developer, setDeveloper] = useState('all');
  const [capability, setCapability] = useState<Capability>('all');
  const models = pricing.data?.models ?? NO_MODELS;
  const cnyPerUsd = pricing.data?.cny_per_usd ?? 0;
  const defaultCurrency: DisplayCurrency = brand.default_currency === 'CNY' ? 'CNY' : 'USD';
  const currency: DisplayCurrency = selectedCurrency ?? defaultCurrency;
  const shown: DisplayCurrency = cnyPerUsd > 0 ? currency : 'USD';

  const developers = useMemo(() => [...new Set(models.map((m) => m.developer).filter(Boolean))].sort(), [models]);
  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    return models.filter((m) => {
      if (developer !== 'all' && m.developer !== developer) return false;
      if (capability === 'reasoning' && !m.reasoning) return false;
      if (capability === 'vision' && !m.vision) return false;
      if (capability === 'tools' && !m.tool_call) return false;
      return !q || m.model_id.toLowerCase().includes(q) || m.name.toLowerCase().includes(q) || m.developer.toLowerCase().includes(q);
    });
  }, [models, search, developer, capability]);
  const anyHighest = filtered.some((m) => m.priced && m.highest_of_channels);

  const columns = [
    t('commercial.portal.pricing.model'),
    t('commercial.portal.pricing.provider'),
    t('commercial.portal.pricing.inputPrice'),
    t('commercial.portal.pricing.outputPrice'),
    t('commercial.portal.pricing.cacheRead'),
    t('commercial.portal.pricing.perRequest'),
    t('commercial.portal.pricing.context'),
    t('commercial.portal.pricing.capabilities'),
  ];

  let body: React.ReactNode;
  if (pricing.isPending) {
    body = Array.from({ length: 5 }, (_, i) => (
      <tr key={i}>
        {columns.map((c) => (
          <td key={c} className='px-4 py-3.5'>
            <Skeleton className='h-4 w-full max-w-24' />
          </td>
        ))}
      </tr>
    ));
  } else if (pricing.isError) {
    body = (
      <tr>
        <td colSpan={columns.length} className='px-4 py-12 text-center text-sm' data-testid='pricing-error'>
          <p className='text-destructive'>{t('commercial.portal.pricing.loadFailed', { message: errorMessage(t, pricing.error) })}</p>
          <Button variant='outline' size='sm' className='mt-3' onClick={() => void pricing.refetch()}>
            {t('common.buttons.retry')}
          </Button>
        </td>
      </tr>
    );
  } else if (filtered.length === 0) {
    body = (
      <tr>
        <td colSpan={columns.length} className='text-muted-foreground px-4 py-12 text-center text-sm'>
          {models.length === 0 ? t('commercial.portal.pricing.noModels') : t('commercial.portal.pricing.noMatch')}
        </td>
      </tr>
    );
  } else {
    body = filtered.map((m) => <ModelRow key={m.model_id} m={m} currency={shown} cnyPerUsd={cnyPerUsd} />);
  }

  return (
    <section id='pricing' className='mx-auto max-w-[1360px] scroll-mt-20 px-4 py-20 sm:px-6 sm:py-24'>
      <div className='flex flex-col justify-between gap-4 md:flex-row md:items-end'>
        <div className='max-w-2xl'>
          <div className='text-muted-foreground font-mono text-xs tracking-wider uppercase'>{t('commercial.portal.pricing.eyebrow')}</div>
          <h2 className='vercel-display-lg mt-2 text-3xl sm:text-4xl'>{t('commercial.portal.pricing.title')}</h2>
          <p className='text-muted-foreground mt-3 text-sm leading-6 sm:text-base'>{t('commercial.portal.pricing.subtitle')}</p>
        </div>
        {cnyPerUsd > 0 && (
          <div
            className='border-border bg-background flex w-fit items-center gap-1 rounded-md border p-1'
            role='group'
            aria-label={t('commercial.portal.pricing.currency')}
          >
            {(['USD', 'CNY'] as const).map((c) => (
              <button
                key={c}
                type='button'
                aria-pressed={currency === c}
                onClick={() => setCurrency(c)}
                className={cn(
                  'rounded px-3 py-1 font-mono text-xs font-medium transition-colors',
                  currency === c ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:text-foreground'
                )}
              >
                {c}
              </button>
            ))}
          </div>
        )}
      </div>

      <div className='mt-10'>
        <CostEstimator models={models} currency={shown} cnyPerUsd={cnyPerUsd} />
      </div>

      <div className='flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between'>
        <div className='relative w-full lg:w-72'>
          <Search className='text-muted-foreground absolute top-2.5 left-3 size-4' />
          <Input
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t('commercial.portal.pricing.searchPlaceholder')}
            aria-label={t('commercial.portal.pricing.searchPlaceholder')}
            className='bg-card pl-9'
          />
        </div>
        <div className='flex flex-wrap gap-1.5'>
          {(
            [
              ['all', t('commercial.portal.pricing.allCapabilities')],
              ['reasoning', t('commercial.portal.pricing.filterReasoning')],
              ['vision', t('commercial.portal.pricing.filterVision')],
              ['tools', t('commercial.portal.pricing.filterTools')],
            ] as const
          ).map(([id, label]) => (
            <Pill key={id} active={capability === id} onClick={() => setCapability(id)}>
              {label}
            </Pill>
          ))}
        </div>
      </div>
      {developers.length > 1 && (
        <div className='mt-3 flex flex-wrap gap-1.5'>
          <Pill active={developer === 'all'} onClick={() => setDeveloper('all')}>
            {t('commercial.portal.pricing.allDevelopers')}
          </Pill>
          {developers.map((d) => (
            <Pill key={d} active={developer === d} onClick={() => setDeveloper(d)}>
              {d}
            </Pill>
          ))}
        </div>
      )}

      <div className='border-border bg-card mt-5 overflow-x-auto rounded-lg border shadow-xs'>
        <table className='w-full min-w-[820px] text-left text-sm' data-testid='pricing-table'>
          <thead className='bg-muted/50 border-border border-b text-xs'>
            <tr>
              {columns.map((c) => (
                <th key={c} className='text-muted-foreground px-4 py-3 font-medium whitespace-nowrap'>
                  {c}
                </th>
              ))}
            </tr>
          </thead>
          <tbody className='divide-border divide-y'>{body}</tbody>
        </table>
      </div>
      <div className='text-muted-foreground mt-3 space-y-1 text-xs leading-5'>
        <p>{t('commercial.portal.pricing.unitNote')}</p>
        {anyHighest && <p>{t('commercial.portal.pricing.highestHint')}</p>}
        {shown === 'CNY' && <p>{t('commercial.portal.pricing.cnyNote', { rate: cnyPerUsd })}</p>}
      </div>
    </section>
  );
}
