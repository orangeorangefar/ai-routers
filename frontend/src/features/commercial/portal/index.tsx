// 职责: 实现 Vercel 风格的高质感中英双语商业门户、实时路由模拟器、互动 Token 成本估算器、实时模型价格表、极性反转套餐区与 6 客户端快速接入文档 (/portal)。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/config/brand.ts
//   frontend/src/routes/portal.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json

import { useMemo, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import {
  Activity,
  ArrowRight,
  ArrowUpRight,
  Calculator,
  Check,
  Copy,
  Cpu,
  Gauge,
  Layers,
  Lock,
  Menu,
  Search,
  ShieldCheck,
  Terminal,
  X,
  Zap,
} from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { BrandLogo } from '@/components/layout/brand-logo';
import { usePublicBrand } from '@/config/brand';
import { useAuthStore } from '@/stores/authStore';
import { commercialPublicApi, formatUSD, microToUSD, type PublicModelPricing } from '../api';

function formatContext(tokens: number): string {
  if (!tokens) return '-';
  if (tokens >= 1_000_000) return `${(tokens / 1_000_000).toFixed(tokens % 1_000_000 === 0 ? 0 : 1)}M`;
  if (tokens >= 1_000) return `${Math.round(tokens / 1_000)}K`;
  return String(tokens);
}

interface SimulatorPreset {
  id: string;
  label: string;
  endpoint: string;
  model: string;
  ttft: string;
  tps: string;
  failover: string;
  protocol: string;
  primaryRegion: string;
  fallbackRegion: string;
  command: (base: string) => string;
}

const SIMULATOR_PRESETS: SimulatorPreset[] = [
  {
    id: 'openai',
    label: 'OpenAI Responses',
    endpoint: '/v1/responses',
    model: 'gpt-5',
    ttft: '138ms',
    tps: '112 tok/s',
    failover: '64ms',
    protocol: 'Native SSE / WS',
    primaryRegion: 'openai-us-east-01',
    fallbackRegion: 'azure-sweden-02',
    command: (base) =>
      `curl ${base}/v1/responses \\\n  -H "Authorization: Bearer $AI_ROUTERS_KEY" \\\n  -H "Content-Type: application/json" \\\n  -d '{"model":"gpt-5","input":"Benchmark adaptive routing."}'`,
  },
  {
    id: 'claude',
    label: 'Claude Code',
    endpoint: '/anthropic/v1/messages',
    model: 'claude-sonnet-4-5',
    ttft: '164ms',
    tps: '89 tok/s',
    failover: '72ms',
    protocol: 'Anthropic Native',
    primaryRegion: 'anthropic-direct-01',
    fallbackRegion: 'bedrock-us-west-02',
    command: (base) =>
      `export ANTHROPIC_BASE_URL="${base}/anthropic"\nexport ANTHROPIC_AUTH_TOKEN="$AI_ROUTERS_KEY"\nclaude --model claude-sonnet-4-5`,
  },
  {
    id: 'codex',
    label: 'Codex CLI',
    endpoint: '/codex/responses',
    model: 'gpt-5-codex',
    ttft: '129ms',
    tps: '126 tok/s',
    failover: '58ms',
    protocol: 'Sticky Session',
    primaryRegion: 'codex-edge-01',
    fallbackRegion: 'openai-pool-03',
    command: (base) =>
      `# ~/.codex/config.toml\nmodel_provider = "airouters"\n[model_providers.airouters]\nbase_url = "${base}/v1"\nwire_api = "responses"`,
  },
  {
    id: 'gemini',
    label: 'Gemini Native',
    endpoint: '/v1beta/models/gemini-2.5-pro:streamGenerateContent',
    model: 'gemini-2.5-pro',
    ttft: '151ms',
    tps: '104 tok/s',
    failover: '69ms',
    protocol: 'Vertex / AI Studio',
    primaryRegion: 'vertex-asia-ne1',
    fallbackRegion: 'gemini-global-02',
    command: (base) =>
      `curl "${base}/v1beta/models/gemini-2.5-pro:generateContent" \\\n  -H "x-goog-api-key: $AI_ROUTERS_KEY" \\\n  -H "Content-Type: application/json" \\\n  -d '{"contents":[{"parts":[{"text":"Summarize failover."}]}]}'`,
  },
];

const FALLBACK_CALC_MODELS: Pick<PublicModelPricing, 'model_id' | 'name' | 'input_per_1m_usd' | 'output_per_1m_usd' | 'cache_read_per_1m_usd'>[] = [
  { model_id: 'claude-sonnet-4-5', name: 'Claude Sonnet 4.5 (Ref)', input_per_1m_usd: 3.6, output_per_1m_usd: 18.0, cache_read_per_1m_usd: 0.36 },
  { model_id: 'gpt-5', name: 'GPT-5 (Ref)', input_per_1m_usd: 1.5, output_per_1m_usd: 12.0, cache_read_per_1m_usd: 0.15 },
  { model_id: 'deepseek-chat', name: 'DeepSeek V3 (Ref)', input_per_1m_usd: 0.33, output_per_1m_usd: 1.32, cache_read_per_1m_usd: 0.08 },
];

export default function CommercialPortal() {
  const { t } = useTranslation();
  const { brand, displayName, tagline, description, apiBaseUrl, isZh } = usePublicBrand();
  const hasToken = Boolean(useAuthStore((s) => s.auth.accessToken));

  const [simId, setSimId] = useState<string>('openai');
  const [search, setSearch] = useState('');
  const [selectedDev, setSelectedDev] = useState('all');
  const [capFilter, setCapFilter] = useState<'all' | 'reasoning' | 'vision' | 'tools'>('all');
  const [displayCurrency, setDisplayCurrency] = useState<'USD' | 'CNY'>('USD');
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [previewApiKey, setPreviewApiKey] = useState('');
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false);

  // Cost estimator state
  const [calcModelId, setCalcModelId] = useState('');
  const [calcInputTokens, setCalcInputTokens] = useState(4000);
  const [calcOutputTokens, setCalcOutputTokens] = useState(1200);
  const [calcReqPerDay, setCalcReqPerDay] = useState(500);
  const [calcCacheHitPct, setCalcCacheHitPct] = useState(35);

  const { data: pricingData } = useQuery({
    queryKey: ['commercial', 'public-pricing'],
    queryFn: () => commercialPublicApi.getPricing(),
    staleTime: 60_000,
  });

  const models = pricingData?.models ?? [];
  const plans = pricingData?.plans ?? [];
  const cnyPerUsd = pricingData?.cny_per_usd ?? brand.cny_per_usd ?? 7.2;

  const activeSim = SIMULATOR_PRESETS.find((p) => p.id === simId) ?? SIMULATOR_PRESETS[0];

  const calcOptions = useMemo(() => {
    const priced = models.filter((m) => m.input_per_1m_usd > 0 || m.output_per_1m_usd > 0);
    return priced.length > 0 ? priced : FALLBACK_CALC_MODELS;
  }, [models]);

  const activeCalcModel = useMemo(() => {
    return calcOptions.find((m) => m.model_id === calcModelId) ?? calcOptions[0];
  }, [calcOptions, calcModelId]);

  const costEstimate = useMemo(() => {
    if (!activeCalcModel) return { perReqUsd: 0, monthlyUsd: 0 };
    const cacheRatio = Math.min(1, Math.max(0, calcCacheHitPct / 100));
    const cachedTokens = calcInputTokens * cacheRatio;
    const freshInputTokens = calcInputTokens - cachedTokens;
    const cachePrice = activeCalcModel.cache_read_per_1m_usd > 0 ? activeCalcModel.cache_read_per_1m_usd : activeCalcModel.input_per_1m_usd * 0.25;
    const perReqUsd =
      (freshInputTokens / 1_000_000) * activeCalcModel.input_per_1m_usd +
      (cachedTokens / 1_000_000) * cachePrice +
      (calcOutputTokens / 1_000_000) * activeCalcModel.output_per_1m_usd;
    const monthlyUsd = perReqUsd * calcReqPerDay * 30;
    return { perReqUsd, monthlyUsd };
  }, [activeCalcModel, calcInputTokens, calcOutputTokens, calcReqPerDay, calcCacheHitPct]);

  const developers = useMemo(() => {
    const set = new Set<string>();
    models.forEach((m) => {
      if (m.developer) set.add(m.developer);
    });
    return Array.from(set).sort();
  }, [models]);

  const filteredModels = useMemo(() => {
    const q = search.trim().toLowerCase();
    return models.filter((m) => {
      if (selectedDev !== 'all' && m.developer !== selectedDev) return false;
      if (capFilter === 'reasoning' && !m.reasoning) return false;
      if (capFilter === 'vision' && !m.vision) return false;
      if (capFilter === 'tools' && !m.tool_call) return false;
      if (!q) return true;
      return (
        m.model_id.toLowerCase().includes(q) ||
        m.name.toLowerCase().includes(q) ||
        m.developer.toLowerCase().includes(q)
      );
    });
  }, [models, search, selectedDev, capFilter]);

  const copyText = (text: string, key: string) => {
    void navigator.clipboard.writeText(text);
    setCopiedKey(key);
    toast.success(t('commercial.portal.docs.copied'));
    setTimeout(() => setCopiedKey(null), 1800);
  };

  const formatRate = (usd: number) => {
    if (usd <= 0) return '-';
    if (displayCurrency === 'CNY') return `¥${(usd * cnyPerUsd).toFixed(3)}`;
    return `$${usd.toFixed(3)}`;
  };

  const base = apiBaseUrl || 'https://api.airouters.dev';
  const effectiveKey = previewApiKey.trim() || 'ar-your-api-key';

  const snippets: Record<string, string> = {
    openai: `import OpenAI from "openai";

const client = new OpenAI({
  baseURL: "${base}/v1",
  apiKey: "${effectiveKey}",
});

const response = await client.responses.create({
  model: "gpt-5",
  input: "Explain adaptive LLM routing in one sentence.",
});
console.log(response.output_text);`,
    anthropic: `import Anthropic from "@anthropic-ai/sdk";

const client = new Anthropic({
  baseURL: "${base}/anthropic",
  apiKey: "${effectiveKey}",
});

const msg = await client.messages.create({
  model: "claude-sonnet-4-5",
  max_tokens: 1024,
  messages: [{ role: "user", content: "Hello from ${displayName}!" }],
});
console.log(msg.content);`,
    claudecode: `# ~/.bashrc or ~/.zshrc
export ANTHROPIC_BASE_URL="${base}/anthropic"
export ANTHROPIC_AUTH_TOKEN="${effectiveKey}"

# Launch Claude Code through ${displayName}
claude`,
    codex: `# ~/.codex/config.toml
model_provider = "airouters"
model = "gpt-5-codex"

[model_providers.airouters]
name = "${displayName}"
base_url = "${base}/v1"
env_key = "AI_ROUTERS_API_KEY"
wire_api = "responses"`,
    gemini: `curl "${base}/v1beta/models/gemini-2.5-pro:generateContent" \\
  -H "Content-Type: application/json" \\
  -H "x-goog-api-key: ${effectiveKey}" \\
  -d '{
    "contents": [{"parts": [{"text": "Hello from Gemini native passthrough."}]}]
  }'`,
    curl: `curl ${base}/v1/chat/completions \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${effectiveKey}" \\
  -d '{
    "model": "claude-sonnet-4-5",
    "stream": true,
    "messages": [{"role": "user", "content": "Hello!"}]
  }'`,
  };

  return (
    <div className='bg-background text-foreground min-h-screen antialiased'>
      {/* Sticky Vercel-style 64px Navbar */}
      <header className='border-border bg-background/85 sticky top-0 z-40 border-b backdrop-blur-md'>
        <div className='mx-auto flex h-16 max-w-[1360px] items-center justify-between px-4 sm:px-6'>
          <div className='flex items-center gap-6'>
            <Link to='/portal' className='flex items-center gap-2.5 transition-opacity hover:opacity-80'>
              <BrandLogo brandLogo={brand.brand_logo_url} className='size-7' />
              <span className='text-[15px] font-semibold tracking-tight'>{displayName}</span>
            </Link>

            <nav className='hidden items-center gap-1 md:flex'>
              {[
                { href: '#architecture', label: t('commercial.portal.navArchitecture') },
                { href: '#pricing', label: t('commercial.portal.viewPricing') },
                { href: '#plans', label: t('commercial.portal.navPlans') },
                { href: '#docs', label: t('commercial.portal.viewDocs') },
              ].map((link) => (
                <a
                  key={link.href}
                  href={link.href}
                  className='text-muted-foreground hover:bg-secondary hover:text-foreground rounded-full px-3 py-1.5 text-sm transition-colors'
                >
                  {link.label}
                </a>
              ))}
            </nav>
          </div>

          <div className='flex items-center gap-1.5 sm:gap-2'>
            <LanguageSwitch />
            <ThemeSwitch />
            {hasToken ? (
              <Link to='/billing'>
                <Button size='sm' className='h-8 rounded-md px-2.5 text-xs font-medium sm:px-3'>
                  {t('commercial.portal.openConsole')}
                  <ArrowRight className='ml-1 size-3.5' />
                </Button>
              </Link>
            ) : (
              <>
                <Link to='/sign-in'>
                  <Button variant='outline' size='sm' className='bg-card h-8 rounded-md px-2.5 text-xs font-medium sm:px-3'>
                    {t('commercial.portal.signIn')}
                  </Button>
                </Link>
                {brand.allow_self_registration && (
                  <Link to='/sign-up'>
                    <Button size='sm' className='h-8 rounded-md px-2.5 text-xs font-medium sm:px-3'>
                      {t('commercial.portal.getStarted')}
                    </Button>
                  </Link>
                )}
              </>
            )}
            <Button
              type='button'
              variant='ghost'
              size='icon'
              className='size-8 md:hidden'
              aria-label='Toggle navigation'
              onClick={() => setMobileMenuOpen((v) => !v)}
            >
              {mobileMenuOpen ? <X className='size-4' /> : <Menu className='size-4' />}
            </Button>
          </div>
        </div>
        {mobileMenuOpen && (
          <nav className='border-border bg-background/95 border-t px-4 py-3 md:hidden'>
            <div className='flex flex-wrap gap-2'>
              {[
                { href: '#architecture', label: t('commercial.portal.navArchitecture') },
                { href: '#pricing', label: t('commercial.portal.viewPricing') },
                { href: '#plans', label: t('commercial.portal.navPlans') },
                { href: '#docs', label: t('commercial.portal.viewDocs') },
              ].map((link) => (
                <a
                  key={link.href}
                  href={link.href}
                  onClick={() => setMobileMenuOpen(false)}
                  className='border-border bg-card text-foreground rounded-full border px-3 py-1.5 text-xs font-medium'
                >
                  {link.label}
                </a>
              ))}
            </div>
          </nav>
        )}
      </header>

      {/* Hero Band: Architectural Grid + Multi-Stop Mesh Gradient (Hero Scale Only) */}
      <section className='border-border relative overflow-hidden border-b'>
        <div className='vercel-grid-pattern pointer-events-none absolute inset-0 opacity-60' />
        <div className='vercel-mesh-hero pointer-events-none absolute inset-x-0 top-0 h-[560px]' />

        <div className='relative mx-auto max-w-[1360px] px-4 pt-16 pb-16 sm:px-6 sm:pt-24 sm:pb-24'>
          {/* Outer Vercel Hairline Frame with Crosshair Corners */}
          <div className='border-border bg-card/75 relative rounded-xl border backdrop-blur-sm'>
            <span className='text-muted-foreground/60 pointer-events-none absolute -top-2.5 -left-2 font-mono text-sm select-none'>+</span>
            <span className='text-muted-foreground/60 pointer-events-none absolute -top-2.5 -right-2 font-mono text-sm select-none'>+</span>
            <span className='text-muted-foreground/60 pointer-events-none absolute -right-2 -bottom-2.5 font-mono text-sm select-none'>+</span>
            <span className='text-muted-foreground/60 pointer-events-none absolute -bottom-2.5 -left-2 font-mono text-sm select-none'>+</span>

            {/* Hero Copy */}
            <div className='mx-auto max-w-5xl px-5 pt-10 pb-10 text-center sm:px-10 sm:pt-16 sm:pb-12'>
              <div className='border-border bg-background/90 text-muted-foreground mb-6 inline-flex max-w-full flex-wrap items-center justify-center gap-x-2 gap-y-1 rounded-full border px-3.5 py-1.5 text-xs'>
                <span className='inline-flex items-center gap-1.5 whitespace-nowrap'>
                  <span className='size-1.5 rounded-full bg-emerald-500' />
                  <span className='font-mono uppercase tracking-wider'>{t('commercial.portal.badge')}</span>
                </span>
                {brand.welcome_credit_usd > 0 && brand.allow_self_registration && (
                  <>
                    <span className='text-border hidden sm:inline'>|</span>
                    <span className='text-foreground font-medium'>
                      {t('commercial.auth.welcomeCreditBanner', { amount: brand.welcome_credit_usd.toFixed(2) })}
                    </span>
                  </>
                )}
              </div>

              <h1 className='vercel-display-xl text-balance text-3xl sm:text-5xl lg:text-[52px]'>{tagline}</h1>
              <p className='text-muted-foreground mx-auto mt-6 max-w-2xl text-base leading-7 sm:text-lg'>{description}</p>

              {/* Marketing-Scale 100px Pill CTAs */}
              <div className='mt-9 flex flex-wrap items-center justify-center gap-3'>
                <Link to={hasToken ? '/billing' : brand.allow_self_registration ? '/sign-up' : '/sign-in'}>
                  <Button size='lg' className='h-12 rounded-full px-7 text-[15px] font-medium'>
                    {hasToken ? t('commercial.portal.openConsole') : t('commercial.portal.getStarted')}
                    <ArrowRight className='ml-1 size-4' />
                  </Button>
                </Link>
                <a href='#pricing'>
                  <Button size='lg' variant='outline' className='bg-card h-12 rounded-full px-7 text-[15px] font-medium'>
                    {t('commercial.portal.viewPricing')}
                  </Button>
                </a>
              </div>
            </div>

            {/* Live Interactive Route Simulator & Telemetry Terminal */}
            <div className='border-border border-t'>
              <div className='border-border flex flex-wrap items-center justify-between gap-3 border-b px-4 py-3 sm:px-6'>
                <div className='flex items-center gap-2'>
                  <Activity className='text-muted-foreground size-3.5' />
                  <span className='text-muted-foreground font-mono text-[11px] tracking-wider uppercase'>
                    {t('commercial.portal.simulator.eyebrow')}
                  </span>
                </div>
                <div className='flex flex-wrap gap-1.5'>
                  {SIMULATOR_PRESETS.map((preset) => (
                    <button
                      key={preset.id}
                      type='button'
                      onClick={() => setSimId(preset.id)}
                      className={`rounded-full px-3 py-1 text-xs font-medium transition-colors ${
                        simId === preset.id
                          ? 'bg-primary text-primary-foreground'
                          : 'bg-secondary text-muted-foreground hover:text-foreground'
                      }`}
                    >
                      {preset.label}
                    </button>
                  ))}
                </div>
              </div>

              <div className='grid lg:grid-cols-12'>
                {/* Left: Live Routing Topology & Telemetry */}
                <div className='border-border flex min-w-0 flex-col justify-between p-4 sm:p-6 lg:col-span-6 lg:border-r'>
                  <div className='min-w-0'>
                    <div className='text-muted-foreground font-mono text-[11px] uppercase tracking-wider'>
                      {t('commercial.portal.simulator.pathLabel')}
                    </div>
                    <div className='mt-4 space-y-2.5'>
                      <div className='border-border bg-background flex min-w-0 items-center justify-between gap-2 rounded-md border px-3 py-2.5'>
                        <div className='flex min-w-0 items-center gap-2'>
                          <span className='bg-primary text-primary-foreground shrink-0 rounded px-1.5 py-0.5 font-mono text-[10px]'>01</span>
                          <span className='truncate font-mono text-xs font-medium'>{activeSim.endpoint}</span>
                        </div>
                        <span className='text-muted-foreground shrink-0 font-mono text-[11px]'>{activeSim.model}</span>
                      </div>

                      <div className='border-border bg-background flex min-w-0 items-center justify-between gap-2 rounded-md border px-3 py-2.5'>
                        <div className='flex min-w-0 items-center gap-2'>
                          <span className='shrink-0 rounded bg-sky-500/15 px-1.5 py-0.5 font-mono text-[10px] text-sky-600 dark:text-sky-400'>02</span>
                          <span className='truncate text-xs font-medium'>{t('commercial.portal.simulator.scorerStep')}</span>
                        </div>
                        <span className='shrink-0 font-mono text-[11px] text-emerald-600 dark:text-emerald-400'>
                          {t('commercial.portal.simulator.okBadge')}
                        </span>
                      </div>

                      <div className='grid grid-cols-1 gap-2.5 sm:grid-cols-2'>
                        <div className='border-emerald-500/40 bg-emerald-500/5 min-w-0 rounded-md border px-3 py-2'>
                          <div className='flex items-center gap-1.5 font-mono text-[10px] text-emerald-600 dark:text-emerald-400'>
                            <span className='size-1.5 rounded-full bg-emerald-500' />
                            {t('commercial.portal.simulator.primary')}
                          </div>
                          <div className='mt-1 truncate font-mono text-xs font-medium'>{activeSim.primaryRegion}</div>
                        </div>
                        <div className='border-border bg-secondary/50 min-w-0 rounded-md border border-dashed px-3 py-2'>
                          <div className='text-muted-foreground font-mono text-[10px]'>{t('commercial.portal.simulator.standby')}</div>
                          <div className='text-muted-foreground mt-1 truncate font-mono text-xs'>{activeSim.fallbackRegion}</div>
                        </div>
                      </div>
                    </div>
                  </div>

                  {/* 4 Telemetry Metrics */}
                  <div className='border-border mt-6 grid grid-cols-2 gap-4 border-t pt-5 sm:grid-cols-4'>
                    <div>
                      <div className='text-muted-foreground font-mono text-[10px] uppercase'>{t('commercial.portal.simulator.latency')}</div>
                      <div className='mt-1 font-mono text-base font-semibold tabular-nums'>{activeSim.ttft}</div>
                    </div>
                    <div>
                      <div className='text-muted-foreground font-mono text-[10px] uppercase'>{t('commercial.portal.simulator.tps')}</div>
                      <div className='mt-1 font-mono text-base font-semibold tabular-nums'>{activeSim.tps}</div>
                    </div>
                    <div>
                      <div className='text-muted-foreground font-mono text-[10px] uppercase'>{t('commercial.portal.simulator.failover')}</div>
                      <div className='mt-1 font-mono text-base font-semibold tabular-nums'>{activeSim.failover}</div>
                    </div>
                    <div>
                      <div className='text-muted-foreground font-mono text-[10px] uppercase'>{t('commercial.portal.simulator.protocol')}</div>
                      <div className='mt-1 truncate font-mono text-xs font-medium'>{activeSim.protocol}</div>
                    </div>
                  </div>
                </div>

                {/* Right: Polarity-Flipped Dark Terminal Mockup */}
                <div className='min-w-0 bg-[#0a0a0a] p-4 text-zinc-100 sm:p-6 lg:col-span-6 lg:rounded-br-xl'>
                  <div className='mb-4 flex items-center justify-between border-b border-zinc-800 pb-3'>
                    <div className='flex items-center gap-1.5'>
                      <span className='size-2.5 rounded-full bg-zinc-700' />
                      <span className='size-2.5 rounded-full bg-zinc-700' />
                      <span className='size-2.5 rounded-full bg-zinc-700' />
                      <span className='ml-2 font-mono text-[11px] text-zinc-400'>terminal — {activeSim.id}</span>
                    </div>
                    <Button
                      variant='ghost'
                      size='sm'
                      className='h-7 gap-1 px-2 font-mono text-[11px] text-zinc-300 hover:bg-zinc-800 hover:text-white'
                      onClick={() => copyText(activeSim.command(base), `sim-${activeSim.id}`)}
                    >
                      {copiedKey === `sim-${activeSim.id}` ? <Check className='size-3' /> : <Copy className='size-3' />}
                      {t('commercial.portal.docs.copy')}
                    </Button>
                  </div>
                  <pre className='overflow-x-auto font-mono text-[13px] leading-6 text-zinc-200'>{activeSim.command(base)}</pre>
                  <div className='mt-5 flex flex-wrap items-center gap-3 border-t border-zinc-800/80 pt-3 font-mono text-[11px] text-zinc-400'>
                    <span className='text-emerald-400'>200 OK</span>
                    <span>x-route-engine: ai-routers/adaptive-v2</span>
                    <span>x-circuit-state: closed</span>
                  </div>
                </div>
              </div>
            </div>
          </div>

          {/* 4-Column Proof Strip */}
          <div className='border-border bg-card mt-8 grid divide-y rounded-lg border sm:grid-cols-2 sm:divide-y-0 lg:grid-cols-4 lg:divide-x'>
            {[
              { icon: Zap, label: '01 / FAILOVER', title: t('commercial.portal.heroStats.failover'), desc: t('commercial.portal.heroStats.failoverDesc') },
              { icon: Layers, label: '02 / PROTOCOLS', title: t('commercial.portal.heroStats.protocols'), desc: t('commercial.portal.heroStats.protocolsDesc') },
              { icon: Lock, label: '03 / BILLING', title: t('commercial.portal.heroStats.billing'), desc: t('commercial.portal.heroStats.billingDesc') },
              { icon: Gauge, label: '04 / TELEMETRY', title: t('commercial.portal.heroStats.observability'), desc: t('commercial.portal.heroStats.observabilityDesc') },
            ].map((item) => (
              <div key={item.label} className='p-6'>
                <div className='text-muted-foreground flex items-center justify-between font-mono text-[11px] tracking-wider'>
                  <span>{item.label}</span>
                  <item.icon className='size-4' />
                </div>
                <div className='mt-3 text-[15px] font-semibold tracking-tight'>{item.title}</div>
                <p className='text-muted-foreground mt-1.5 text-xs leading-5'>{item.desc}</p>
              </div>
            ))}
          </div>
        </div>
      </section>

      {/* Architecture Band — Clean Hairline 2x2 Grid */}
      <section id='architecture' className='mx-auto max-w-[1360px] px-4 py-20 sm:px-6 sm:py-24'>
        <div className='max-w-2xl'>
          <div className='text-muted-foreground font-mono text-xs tracking-wider uppercase'>{t('commercial.portal.features.eyebrow')}</div>
          <h2 className='vercel-display-lg mt-2 text-3xl sm:text-4xl'>{t('commercial.portal.features.title')}</h2>
          <p className='text-muted-foreground mt-3 text-base leading-7'>{t('commercial.portal.features.subtitle')}</p>
        </div>

        <div className='border-border bg-card mt-10 grid overflow-hidden rounded-xl border md:grid-cols-2'>
          {[
            { num: '01', icon: Gauge, title: t('commercial.portal.features.adaptive'), desc: t('commercial.portal.features.adaptiveDesc') },
            { num: '02', icon: ShieldCheck, title: t('commercial.portal.features.circuit'), desc: t('commercial.portal.features.circuitDesc') },
            { num: '03', icon: Terminal, title: t('commercial.portal.features.native'), desc: t('commercial.portal.features.nativeDesc') },
            { num: '04', icon: Cpu, title: t('commercial.portal.features.billing'), desc: t('commercial.portal.features.billingDesc') },
          ].map((feat, idx) => (
            <div
              key={feat.num}
              className={`border-border p-8 transition-colors hover:bg-secondary/40 ${idx < 2 ? 'border-b' : ''} ${idx % 2 === 0 ? 'md:border-r' : ''}`}
            >
              <div className='flex items-center justify-between'>
                <span className='text-muted-foreground font-mono text-xs'>{feat.num}</span>
                <div className='border-border bg-background flex size-8 items-center justify-center rounded-md border'>
                  <feat.icon className='size-4' />
                </div>
              </div>
              <h3 className='mt-5 text-lg font-semibold tracking-tight'>{feat.title}</h3>
              <p className='text-muted-foreground mt-2 text-sm leading-6'>{feat.desc}</p>
            </div>
          ))}
        </div>
      </section>

      {/* Polarity-Flipped Subscription Plans Band */}
      {plans.length > 0 && (
        <section id='plans' className='border-border bg-card border-y py-20 sm:py-24'>
          <div className='mx-auto max-w-[1360px] px-4 sm:px-6'>
            <div className='max-w-2xl'>
              <div className='text-muted-foreground font-mono text-xs tracking-wider uppercase'>{t('commercial.portal.pricing.plansEyebrow')}</div>
              <h2 className='vercel-display-lg mt-2 text-3xl sm:text-4xl'>{t('commercial.portal.pricing.plansTitle')}</h2>
              <p className='text-muted-foreground mt-3 text-base leading-7'>{t('commercial.portal.pricing.plansSubtitle')}</p>
            </div>

            <div className='mt-10 grid gap-6 md:grid-cols-3'>
              {plans.map((plan, idx) => {
                const isFeatured = idx === 1;
                const priceUsd = microToUSD(plan.price_micro);
                const estCny = (priceUsd * cnyPerUsd).toFixed(0);
                return (
                  <div
                    key={plan.id}
                    className={`flex flex-col justify-between rounded-xl border p-8 transition-shadow ${
                      isFeatured
                        ? 'bg-foreground text-background border-foreground shadow-md'
                        : 'bg-background text-foreground border-border shadow-xs'
                    }`}
                  >
                    <div>
                      <div className='flex items-center justify-between gap-2'>
                        <h3 className='text-xl font-semibold tracking-tight'>{isZh ? plan.name_zh : plan.name_en}</h3>
                        {isFeatured && (
                          <span className='bg-background text-foreground shrink-0 whitespace-nowrap rounded-full px-2.5 py-0.5 font-mono text-[11px] font-medium'>
                            {t('commercial.portal.pricing.recommended')}
                          </span>
                        )}
                      </div>
                      <p className={`mt-2 min-h-[44px] text-sm leading-6 ${isFeatured ? 'text-background/75' : 'text-muted-foreground'}`}>
                        {isZh ? plan.desc_zh : plan.desc_en}
                      </p>

                      <div className='mt-6 flex items-baseline gap-1.5'>
                        <span className='text-4xl font-semibold tracking-tight tabular-nums'>${priceUsd.toFixed(2)}</span>
                        <span className={`text-sm ${isFeatured ? 'text-background/70' : 'text-muted-foreground'}`}>
                          {t('commercial.portal.pricing.perPeriod', { days: plan.duration_days })}
                        </span>
                      </div>
                      <div className={`mt-1 font-mono text-xs tabular-nums ${isFeatured ? 'text-background/60' : 'text-muted-foreground'}`}>
                        ≈ ¥{estCny} CNY
                      </div>

                      <div className={`mt-6 space-y-3 border-t pt-6 text-sm ${isFeatured ? 'border-background/15' : 'border-border'}`}>
                        <div className='flex items-center justify-between'>
                          <span className={isFeatured ? 'text-background/75' : 'text-muted-foreground'}>
                            {t('commercial.portal.pricing.dailyQuota')}
                          </span>
                          <span className='font-mono font-medium tabular-nums'>
                            {plan.daily_quota_micro > 0 ? formatUSD(plan.daily_quota_micro, 2) : t('commercial.portal.pricing.unlimited')}
                          </span>
                        </div>
                        <div className='flex items-center justify-between'>
                          <span className={isFeatured ? 'text-background/75' : 'text-muted-foreground'}>
                            {t('commercial.portal.pricing.monthlyQuota')}
                          </span>
                          <span className='font-mono font-medium tabular-nums'>
                            {plan.monthly_quota_micro > 0
                              ? formatUSD(plan.monthly_quota_micro, 2)
                              : t('commercial.portal.pricing.unlimited')}
                          </span>
                        </div>
                        <div className='flex items-center justify-between gap-2'>
                          <span className={isFeatured ? 'text-background/75' : 'text-muted-foreground'}>
                            {t('commercial.portal.pricing.modelScope')}
                          </span>
                          <span className='truncate font-mono text-xs'>
                            {plan.allowed_models && plan.allowed_models.length > 0
                              ? plan.allowed_models.join(', ')
                              : t('commercial.portal.pricing.allModelsIncluded')}
                          </span>
                        </div>
                      </div>
                    </div>

                    <Link to={hasToken ? '/billing' : '/sign-up'} className='mt-8 block'>
                      <Button
                        className={`h-11 w-full rounded-full text-sm font-medium ${
                          isFeatured
                            ? 'bg-background text-foreground hover:bg-background/90'
                            : 'bg-primary text-primary-foreground hover:bg-primary/90'
                        }`}
                      >
                        {t('commercial.portal.pricing.subscribeNow')}
                        <ArrowRight className='ml-1 size-4' />
                      </Button>
                    </Link>
                  </div>
                );
              })}
            </div>
          </div>
        </section>
      )}

      {/* Live Model Pricing + Interactive Token Cost Estimator */}
      <section id='pricing' className='mx-auto max-w-[1360px] px-4 py-20 sm:px-6 sm:py-24'>
        {/* Interactive Cost Estimator */}
        <div className='border-border bg-card mb-14 rounded-xl border p-6 shadow-xs sm:p-8'>
          <div className='flex flex-col justify-between gap-4 border-b border-border pb-6 md:flex-row md:items-end'>
            <div>
              <div className='text-muted-foreground flex items-center gap-2 font-mono text-xs tracking-wider uppercase'>
                <Calculator className='size-3.5' />
                {t('commercial.portal.calculator.eyebrow')}
              </div>
              <h3 className='mt-2 text-2xl font-semibold tracking-tight'>{t('commercial.portal.calculator.title')}</h3>
            </div>
            <div className='flex items-center gap-1 rounded-md border border-border bg-background p-1'>
              {(['USD', 'CNY'] as const).map((cur) => (
                <button
                  key={cur}
                  type='button'
                  onClick={() => setDisplayCurrency(cur)}
                  className={`rounded px-3 py-1 font-mono text-xs font-medium transition-colors ${
                    displayCurrency === cur ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:text-foreground'
                  }`}
                >
                  {cur}
                </button>
              ))}
            </div>
          </div>

          <div className='mt-6 grid gap-6 lg:grid-cols-12'>
            <div className='grid gap-4 sm:grid-cols-2 lg:col-span-8'>
              <div className='space-y-1.5 sm:col-span-2'>
                <Label className='font-mono text-xs uppercase'>{t('commercial.portal.calculator.modelLabel')}</Label>
                <select
                  value={activeCalcModel?.model_id ?? ''}
                  onChange={(e) => setCalcModelId(e.target.value)}
                  className='border-input bg-background text-foreground h-10 w-full rounded-md border px-3 font-mono text-sm outline-none focus:border-ring'
                >
                  {calcOptions.map((m) => (
                    <option key={m.model_id} value={m.model_id}>
                      {t('commercial.portal.calculator.optionRate', {
                        model: m.model_id,
                        inRate: formatRate(m.input_per_1m_usd),
                        outRate: formatRate(m.output_per_1m_usd),
                      })}
                    </option>
                  ))}
                </select>
              </div>

              <div className='space-y-1.5'>
                <div className='flex justify-between text-xs'>
                  <Label>{t('commercial.portal.calculator.inputTokens')}</Label>
                  <span className='font-mono tabular-nums'>{calcInputTokens.toLocaleString()}</span>
                </div>
                <Input
                  type='range'
                  min={200}
                  max={64000}
                  step={200}
                  value={calcInputTokens}
                  onChange={(e) => setCalcInputTokens(Number(e.target.value))}
                  className='h-8 cursor-pointer px-0 shadow-none border-0'
                />
              </div>

              <div className='space-y-1.5'>
                <div className='flex justify-between text-xs'>
                  <Label>{t('commercial.portal.calculator.outputTokens')}</Label>
                  <span className='font-mono tabular-nums'>{calcOutputTokens.toLocaleString()}</span>
                </div>
                <Input
                  type='range'
                  min={100}
                  max={16000}
                  step={100}
                  value={calcOutputTokens}
                  onChange={(e) => setCalcOutputTokens(Number(e.target.value))}
                  className='h-8 cursor-pointer px-0 shadow-none border-0'
                />
              </div>

              <div className='space-y-1.5'>
                <div className='flex justify-between text-xs'>
                  <Label>{t('commercial.portal.calculator.requestsPerDay')}</Label>
                  <span className='font-mono tabular-nums'>{calcReqPerDay.toLocaleString()}</span>
                </div>
                <Input
                  type='range'
                  min={50}
                  max={20000}
                  step={50}
                  value={calcReqPerDay}
                  onChange={(e) => setCalcReqPerDay(Number(e.target.value))}
                  className='h-8 cursor-pointer px-0 shadow-none border-0'
                />
              </div>

              <div className='space-y-1.5'>
                <div className='flex justify-between text-xs'>
                  <Label>{t('commercial.portal.calculator.cacheHit')}</Label>
                  <span className='font-mono tabular-nums'>{calcCacheHitPct}%</span>
                </div>
                <Input
                  type='range'
                  min={0}
                  max={90}
                  step={5}
                  value={calcCacheHitPct}
                  onChange={(e) => setCalcCacheHitPct(Number(e.target.value))}
                  className='h-8 cursor-pointer px-0 shadow-none border-0'
                />
              </div>
            </div>

            <div className='border-border bg-background flex flex-col justify-between rounded-lg border p-5 lg:col-span-4'>
              <div className='space-y-4'>
                <div>
                  <div className='text-muted-foreground font-mono text-[11px] uppercase'>{t('commercial.portal.calculator.perRequest')}</div>
                  <div className='mt-1 font-mono text-2xl font-semibold tabular-nums'>
                    {displayCurrency === 'CNY'
                      ? `¥${(costEstimate.perReqUsd * cnyPerUsd).toFixed(4)}`
                      : `$${costEstimate.perReqUsd.toFixed(5)}`}
                  </div>
                </div>
                <div className='border-border border-t pt-4'>
                  <div className='text-muted-foreground font-mono text-[11px] uppercase'>{t('commercial.portal.calculator.monthlyCost')}</div>
                  <div className='mt-1 font-mono text-3xl font-semibold tracking-tight tabular-nums'>
                    {displayCurrency === 'CNY'
                      ? `¥${(costEstimate.monthlyUsd * cnyPerUsd).toFixed(2)}`
                      : `$${costEstimate.monthlyUsd.toFixed(2)}`}
                  </div>
                  <div className='text-muted-foreground mt-1 font-mono text-xs tabular-nums'>
                    {t('commercial.portal.calculator.approxMonthly', {
                      amount:
                        displayCurrency === 'CNY'
                          ? `$${costEstimate.monthlyUsd.toFixed(2)} USD`
                          : `¥${(costEstimate.monthlyUsd * cnyPerUsd).toFixed(2)} CNY`,
                    })}
                  </div>
                </div>
              </div>
              <Link to={hasToken ? '/billing' : '/sign-up'} className='mt-5 block'>
                <Button variant='outline' className='w-full rounded-full text-xs'>
                  {t('commercial.portal.getStarted')}
                  <ArrowUpRight className='ml-1 size-3.5' />
                </Button>
              </Link>
            </div>
          </div>
        </div>

        {/* Live Model Catalog Table */}
        <div className='flex flex-col justify-between gap-4 md:flex-row md:items-end'>
          <div>
            <div className='text-muted-foreground font-mono text-xs tracking-wider uppercase'>{t('commercial.portal.pricing.eyebrow')}</div>
            <h2 className='vercel-display-lg mt-2 text-3xl sm:text-4xl'>{t('commercial.portal.pricing.title')}</h2>
            <p className='text-muted-foreground mt-2 text-sm sm:text-base'>
              {t('commercial.portal.pricing.subtitle')} · {t('commercial.portal.pricing.clickToCopy')}
            </p>
          </div>
          <div className='relative w-full md:w-72'>
            <Search className='text-muted-foreground absolute top-2.5 left-3 size-4' />
            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={t('commercial.portal.pricing.searchPlaceholder')}
              className='bg-card pl-9'
            />
          </div>
        </div>

        <div className='mt-5 flex flex-wrap items-center justify-between gap-3'>
          <div className='flex flex-wrap gap-1.5'>
            <Button
              size='sm'
              variant={selectedDev === 'all' ? 'default' : 'outline'}
              className='h-7 rounded-full px-3 text-xs'
              onClick={() => setSelectedDev('all')}
            >
              {t('commercial.portal.pricing.allDevelopers')}
            </Button>
            {developers.map((dev) => (
              <Button
                key={dev}
                size='sm'
                variant={selectedDev === dev ? 'default' : 'outline'}
                className='h-7 rounded-full px-3 text-xs capitalize'
                onClick={() => setSelectedDev(dev)}
              >
                {dev}
              </Button>
            ))}
          </div>

          <div className='flex flex-wrap gap-1.5'>
            {(
              [
                { id: 'all', label: t('commercial.portal.pricing.allCapabilities') },
                { id: 'reasoning', label: t('commercial.portal.pricing.filterReasoning') },
                { id: 'vision', label: t('commercial.portal.pricing.filterVision') },
                { id: 'tools', label: t('commercial.portal.pricing.filterTools') },
              ] as const
            ).map((f) => (
              <button
                key={f.id}
                type='button'
                onClick={() => setCapFilter(f.id)}
                className={`rounded-full border px-2.5 py-1 font-mono text-[11px] transition-colors ${
                  capFilter === f.id
                    ? 'border-foreground bg-foreground text-background'
                    : 'border-border bg-card text-muted-foreground hover:text-foreground'
                }`}
              >
                {f.label}
              </button>
            ))}
          </div>
        </div>

        <div className='border-border bg-card mt-5 overflow-x-auto rounded-lg border shadow-xs'>
          <table className='w-full min-w-[680px] text-left text-sm'>
            <thead className='bg-muted/50 border-border border-b font-mono text-[11px] tracking-wider uppercase'>
              <tr>
                <th className='text-muted-foreground whitespace-nowrap px-4 py-3 font-medium'>{t('commercial.portal.pricing.model')}</th>
                <th className='text-muted-foreground whitespace-nowrap px-4 py-3 font-medium'>{t('commercial.portal.pricing.provider')}</th>
                <th className='text-muted-foreground whitespace-nowrap px-4 py-3 font-medium'>{t('commercial.portal.pricing.inputPrice')}</th>
                <th className='text-muted-foreground whitespace-nowrap px-4 py-3 font-medium'>{t('commercial.portal.pricing.outputPrice')}</th>
                <th className='text-muted-foreground whitespace-nowrap px-4 py-3 font-medium'>{t('commercial.portal.pricing.cacheRead')}</th>
                <th className='text-muted-foreground whitespace-nowrap px-4 py-3 font-medium'>{t('commercial.portal.pricing.context')}</th>
                <th className='text-muted-foreground whitespace-nowrap px-4 py-3 font-medium'>{t('commercial.portal.pricing.capabilities')}</th>
              </tr>
            </thead>
            <tbody className='divide-border divide-y'>
              {filteredModels.length === 0 ? (
                <tr>
                  <td colSpan={7} className='text-muted-foreground px-4 py-12 text-center text-sm'>
                    {t('commercial.portal.pricing.noModels')}
                  </td>
                </tr>
              ) : (
                filteredModels.map((m) => (
                  <tr key={m.model_id} className='hover:bg-secondary/50 transition-colors'>
                    <td className='px-4 py-3'>
                      <button
                        type='button'
                        onClick={() => copyText(m.model_id, `model-${m.model_id}`)}
                        className='group inline-flex items-center gap-1.5 text-left font-mono text-xs font-medium hover:underline'
                      >
                        <span>{m.model_id}</span>
                        {copiedKey === `model-${m.model_id}` ? (
                          <Check className='size-3 text-emerald-500' />
                        ) : (
                          <Copy className='text-muted-foreground size-3 opacity-0 transition-opacity group-hover:opacity-100' />
                        )}
                      </button>
                      {m.name && m.name !== m.model_id && <div className='text-muted-foreground text-xs'>{m.name}</div>}
                    </td>
                    <td className='px-4 py-3 text-xs capitalize'>{m.developer || '-'}</td>
                    <td className='px-4 py-3 font-mono text-xs tabular-nums'>{formatRate(m.input_per_1m_usd)}</td>
                    <td className='px-4 py-3 font-mono text-xs tabular-nums'>{formatRate(m.output_per_1m_usd)}</td>
                    <td className='px-4 py-3 font-mono text-xs tabular-nums'>{formatRate(m.cache_read_per_1m_usd)}</td>
                    <td className='px-4 py-3 font-mono text-xs tabular-nums'>{formatContext(m.context_window)}</td>
                    <td className='px-4 py-3'>
                      <div className='flex flex-wrap gap-1'>
                        {m.reasoning && <Badge variant='secondary' className='font-mono text-[10px]'>Reasoning</Badge>}
                        {m.vision && <Badge variant='secondary' className='font-mono text-[10px]'>Vision</Badge>}
                        {m.tool_call && <Badge variant='secondary' className='font-mono text-[10px]'>Tools</Badge>}
                      </div>
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      </section>

      {/* Polarity-Flipped Dark Band — 5-Minute Developer Integration */}
      <section id='docs' className='border-y border-zinc-800 bg-[#0a0a0a] py-20 text-zinc-100 sm:py-24'>
        <div className='mx-auto max-w-[1360px] px-4 sm:px-6'>
          <div className='flex flex-col justify-between gap-6 lg:flex-row lg:items-end'>
            <div className='max-w-2xl'>
              <div className='font-mono text-xs tracking-wider text-zinc-400 uppercase'>{t('commercial.portal.docs.eyebrow')}</div>
              <h2 className='vercel-display-lg mt-2 text-3xl text-white sm:text-4xl'>{t('commercial.portal.docs.title')}</h2>
              <p className='mt-3 text-base leading-7 text-zinc-400'>{t('commercial.portal.docs.subtitle')}</p>
            </div>
            <div className='w-full max-w-sm space-y-1.5'>
              <label className='block font-mono text-[11px] text-zinc-400 uppercase'>{t('commercial.portal.docs.previewKeyLabel')}</label>
              <input
                type='password'
                value={previewApiKey}
                onChange={(e) => setPreviewApiKey(e.target.value)}
                placeholder={t('commercial.portal.docs.previewKeyPlaceholder')}
                className='h-9 w-full rounded-md border border-zinc-800 bg-zinc-950 px-3 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 focus:border-zinc-500 focus:outline-none'
              />
            </div>
          </div>

          <div className='mt-8 flex flex-col justify-between gap-3 rounded-lg border border-zinc-800 bg-zinc-950 p-4 sm:flex-row sm:items-center'>
            <div>
              <div className='font-mono text-[11px] text-zinc-400 uppercase'>{t('commercial.portal.docs.baseUrlLabel')}</div>
              <code className='mt-0.5 block font-mono text-sm font-medium text-white'>{base}/v1</code>
            </div>
            <Button
              variant='outline'
              size='sm'
              className='h-8 gap-1.5 border-zinc-700 bg-zinc-900 text-xs text-zinc-100 hover:bg-zinc-800 hover:text-white'
              onClick={() => copyText(`${base}/v1`, 'base')}
            >
              {copiedKey === 'base' ? <Check className='size-3.5 text-emerald-400' /> : <Copy className='size-3.5' />}
              {t('commercial.portal.docs.copy')}
            </Button>
          </div>

          <Tabs defaultValue='openai' className='mt-6'>
            <TabsList className='h-auto flex-wrap gap-1 border border-zinc-800 bg-zinc-950 p-1'>
              {(['openai', 'anthropic', 'claudecode', 'codex', 'gemini', 'curl'] as const).map((tab) => (
                <TabsTrigger
                  key={tab}
                  value={tab}
                  className='rounded px-3 py-1.5 font-mono text-xs text-zinc-400 data-[state=active]:bg-zinc-100 data-[state=active]:text-zinc-950'
                >
                  {t(`commercial.portal.docs.tabs.${tab}`)}
                </TabsTrigger>
              ))}
            </TabsList>
            {Object.entries(snippets).map(([key, code]) => (
              <TabsContent key={key} value={key} className='mt-4'>
                <div className='relative overflow-hidden rounded-lg border border-zinc-800 bg-black'>
                  <Button
                    variant='ghost'
                    size='sm'
                    className='absolute top-3 right-3 h-7 gap-1 font-mono text-xs text-zinc-300 hover:bg-zinc-800 hover:text-white'
                    onClick={() => copyText(code, key)}
                  >
                    {copiedKey === key ? <Check className='size-3.5 text-emerald-400' /> : <Copy className='size-3.5' />}
                    {t('commercial.portal.docs.copy')}
                  </Button>
                  <pre className='overflow-x-auto p-6 font-mono text-[13px] leading-6 text-zinc-200'>{code}</pre>
                </div>
              </TabsContent>
            ))}
          </Tabs>
        </div>
      </section>

      {/* Clean 4-Column Vercel Footer */}
      <footer className='bg-background py-14'>
        <div className='mx-auto max-w-[1360px] px-4 sm:px-6'>
          <div className='grid gap-8 sm:grid-cols-2 lg:grid-cols-4'>
            <div className='space-y-3'>
              <div className='flex items-center gap-2'>
                <BrandLogo brandLogo={brand.brand_logo_url} className='size-5' />
                <span className='text-sm font-semibold tracking-tight'>{displayName}</span>
              </div>
              <p className='text-muted-foreground text-xs leading-5'>{t('commercial.portal.footer.rights')}</p>
              <div className='inline-flex items-center gap-2 rounded-full border border-border bg-card px-2.5 py-1 text-[11px]'>
                <span className='size-1.5 rounded-full bg-emerald-500' />
                <span className='text-muted-foreground font-mono'>{t('commercial.portal.liveStatus')}</span>
              </div>
            </div>

            <div>
              <div className='text-foreground font-mono text-[11px] font-medium tracking-wider uppercase'>
                {t('commercial.portal.footer.product')}
              </div>
              <ul className='text-muted-foreground mt-3 space-y-2 text-xs'>
                <li><a href='#architecture' className='hover:text-foreground transition-colors'>{t('commercial.portal.navArchitecture')}</a></li>
                <li><a href='#pricing' className='hover:text-foreground transition-colors'>{t('commercial.portal.viewPricing')}</a></li>
                <li><a href='#plans' className='hover:text-foreground transition-colors'>{t('commercial.portal.navPlans')}</a></li>
              </ul>
            </div>

            <div>
              <div className='text-foreground font-mono text-[11px] font-medium tracking-wider uppercase'>
                {t('commercial.portal.footer.protocols')}
              </div>
              <ul className='text-muted-foreground mt-3 space-y-2 font-mono text-xs'>
                <li>OpenAI /v1/responses</li>
                <li>Anthropic /anthropic/v1</li>
                <li>Gemini /v1beta/models</li>
                <li>Realtime WebSocket</li>
              </ul>
            </div>

            <div>
              <div className='text-foreground font-mono text-[11px] font-medium tracking-wider uppercase'>
                {t('commercial.portal.footer.console')}
              </div>
              <ul className='text-muted-foreground mt-3 space-y-2 text-xs'>
                <li><Link to='/sign-in' className='hover:text-foreground transition-colors'>{t('commercial.portal.signIn')}</Link></li>
                {brand.allow_self_registration && (
                  <li><Link to='/sign-up' className='hover:text-foreground transition-colors'>{t('commercial.portal.getStarted')}</Link></li>
                )}
                <li><Link to='/billing' className='hover:text-foreground transition-colors'>{t('commercial.nav.billing')}</Link></li>
                {brand.support_email && (
                  <li>
                    <a href={`mailto:${brand.support_email}`} className='hover:text-foreground transition-colors'>
                      {t('commercial.portal.footer.support')}: {brand.support_email}
                    </a>
                  </li>
                )}
              </ul>
            </div>
          </div>
        </div>
      </footer>
    </div>
  );
}
