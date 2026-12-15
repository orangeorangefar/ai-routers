// 职责: 公开官网 (/portal)：公告条、产品能力、订阅套餐、模型价格与费用估算、各客户端接入示例，页脚展示运营方公开的客服与备案信息。
// 关联文件:
//   frontend/src/features/commercial/portal/pricing-section.tsx
//   frontend/src/features/commercial/portal/announcement-bar.tsx
//   frontend/src/features/commercial/site.ts
//   frontend/src/features/auth/data/auth-config.ts
//   frontend/src/config/brand.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   注册入口只看 auth-config 的 registration_mode（后端已合并 allow_self_registration 与商业化开关）；加载中或关闭时只给登录。
//   客服邮箱、帮助链接、备案号都来自 /commercial/public/site，没有就不展示，不写死域名或邮箱。
//   ICP 备案号按工信部要求链接到 beian.miit.gov.cn；公安备案号只链接后端给的地址。
//   页面上只写网关真实具备的能力，不放延迟、吞吐等没有数据来源的指标。
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import { ArrowRight, Cpu, Layers, Menu, Network, Wallet, X } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { useAuthStore } from '@/stores/authStore';
import { Button } from '@/components/ui/button';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { BrandLogo } from '@/components/layout/brand-logo';
import { usePublicBrand } from '@/config/brand';
import { useAuthConfig } from '@/features/auth/data/auth-config';
import { commercialPublicApi, formatUSD, microToUSD } from '../api';
import { useSiteInfo } from '../site';
import { AnnouncementBar } from './announcement-bar';
import { CopyTextButton } from './copy-text-button';
import { formatAmount } from './prices';
import { PricingSection } from './pricing-section';

const SNIPPET_TABS = ['openai', 'anthropic', 'claudecode', 'codex', 'gemini', 'curl'] as const;

function snippets(base: string, displayName: string): Record<(typeof SNIPPET_TABS)[number], string> {
  return {
    openai: `import OpenAI from "openai";

const client = new OpenAI({
  baseURL: "${base}/v1",
  apiKey: process.env.AI_ROUTERS_API_KEY,
});

const response = await client.responses.create({
  model: "gpt-5",
  input: "Hello!",
});
console.log(response.output_text);`,
    anthropic: `import Anthropic from "@anthropic-ai/sdk";

const client = new Anthropic({
  baseURL: "${base}/anthropic",
  apiKey: process.env.AI_ROUTERS_API_KEY,
});

const message = await client.messages.create({
  model: "claude-sonnet-4-5",
  max_tokens: 1024,
  messages: [{ role: "user", content: "Hello!" }],
});
console.log(message.content);`,
    claudecode: `# ~/.zshrc or ~/.bashrc
export ANTHROPIC_BASE_URL="${base}/anthropic"
export ANTHROPIC_AUTH_TOKEN="$AI_ROUTERS_API_KEY"

claude`,
    codex: `# ~/.codex/config.toml
model_provider = "ai-routers"
model = "gpt-5-codex"

[model_providers.ai-routers]
name = ${JSON.stringify(displayName)}
base_url = "${base}/v1"
env_key = "AI_ROUTERS_API_KEY"
wire_api = "responses"`,
    gemini: `curl "${base}/v1beta/models/gemini-2.5-pro:generateContent" \\
  -H "Content-Type: application/json" \\
  -H "x-goog-api-key: $AI_ROUTERS_API_KEY" \\
  -d '{"contents": [{"parts": [{"text": "Hello!"}]}]}'`,
    curl: `curl ${base}/v1/chat/completions \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer $AI_ROUTERS_API_KEY" \\
  -d '{
    "model": "claude-sonnet-4-5",
    "messages": [{"role": "user", "content": "Hello!"}]
  }'`,
  };
}

export default function CommercialPortal() {
  const { t } = useTranslation();
  const { brand, displayName, tagline, description, apiBaseUrl, docsUrl, isZh } = usePublicBrand();
  const hasToken = Boolean(useAuthStore((s) => s.auth.accessToken));
  const authConfig = useAuthConfig();
  const site = useSiteInfo();
  const pricing = useQuery({
    queryKey: ['commercial', 'public-pricing'],
    queryFn: () => commercialPublicApi.getPricing(),
    staleTime: 60_000,
  });
  const [menuOpen, setMenuOpen] = useState(false);

  const mode = authConfig.data?.registration_mode;
  const canRegister = mode === 'open' || mode === 'invite_only';
  const plans = pricing.data?.plans ?? [];
  const cnyPerUsd = pricing.data?.cny_per_usd ?? 0;
  const base = apiBaseUrl.replace(/\/+$/, '');
  const code = snippets(base, displayName);
  const supportEmail = site.data?.support_email || brand.support_email;
  const supportUrl = site.data?.support_url;

  const navLinks = [
    { href: '#features', label: t('commercial.portal.navArchitecture') },
    { href: '#pricing', label: t('commercial.portal.viewPricing') },
    ...(plans.length > 0 ? [{ href: '#plans', label: t('commercial.portal.navPlans') }] : []),
    { href: '#docs', label: t('commercial.portal.viewDocs') },
  ];

  const primaryCta = hasToken
    ? { to: '/billing' as const, label: t('commercial.portal.openConsole') }
    : canRegister
      ? { to: '/sign-up' as const, label: t('commercial.portal.getStarted') }
      : { to: '/sign-in' as const, label: t('commercial.portal.signIn') };

  const authButtons = hasToken ? (
    <Button asChild size='sm' className='h-8 rounded-md px-3 text-xs font-medium'>
      <Link to='/billing'>
        {t('commercial.portal.openConsole')}
        <ArrowRight className='ml-1 size-3.5' />
      </Link>
    </Button>
  ) : (
    <>
      <Button asChild variant='outline' size='sm' className='bg-card h-8 rounded-md px-3 text-xs font-medium'>
        <Link to='/sign-in'>{t('commercial.portal.signIn')}</Link>
      </Button>
      {canRegister && (
        <Button asChild size='sm' className='h-8 rounded-md px-3 text-xs font-medium'>
          <Link to='/sign-up'>{t('commercial.portal.signUp')}</Link>
        </Button>
      )}
    </>
  );

  const features = [
    { icon: Layers, title: t('commercial.portal.features.protocols'), desc: t('commercial.portal.features.protocolsDesc') },
    { icon: Network, title: t('commercial.portal.features.routing'), desc: t('commercial.portal.features.routingDesc') },
    { icon: Wallet, title: t('commercial.portal.features.billing'), desc: t('commercial.portal.features.billingDesc') },
    { icon: Cpu, title: t('commercial.portal.features.plans'), desc: t('commercial.portal.features.plansDesc') },
  ];

  const legalLinks = [
    { to: '/terms' as const, label: t('commercial.legal.termsTitle') },
    { to: '/privacy' as const, label: t('commercial.legal.privacyTitle') },
    { to: '/refund' as const, label: t('commercial.legal.refundTitle') },
    { to: '/acceptable-use' as const, label: t('commercial.legal.acceptableUseTitle') },
  ];

  return (
    <div className='bg-background text-foreground min-h-screen antialiased'>
      <AnnouncementBar />

      <header className='border-border bg-background/85 sticky top-0 z-40 border-b backdrop-blur-md'>
        <div className='mx-auto flex h-16 max-w-[1360px] items-center justify-between gap-3 px-4 sm:px-6'>
          <div className='flex min-w-0 items-center gap-6'>
            <Link to='/portal' className='flex min-w-0 items-center gap-2.5 transition-opacity hover:opacity-80'>
              <BrandLogo brandLogo={brand.brand_logo_url} className='size-7 shrink-0' />
              <span className='truncate text-[15px] font-semibold tracking-tight'>{displayName}</span>
            </Link>
            <nav className='hidden items-center gap-1 md:flex'>
              {navLinks.map((link) => (
                <a
                  key={link.href}
                  href={link.href}
                  className='text-muted-foreground hover:bg-secondary hover:text-foreground rounded-full px-3 py-1.5 text-sm whitespace-nowrap transition-colors'
                >
                  {link.label}
                </a>
              ))}
            </nav>
          </div>
          <div className='flex shrink-0 items-center gap-1.5 sm:gap-2'>
            <LanguageSwitch />
            <ThemeSwitch />
            <div className='hidden items-center gap-2 sm:flex'>{authButtons}</div>
            <Button
              type='button'
              variant='ghost'
              size='icon'
              className='size-8 md:hidden'
              aria-label={t('commercial.portal.menu')}
              aria-expanded={menuOpen}
              onClick={() => setMenuOpen((v) => !v)}
            >
              {menuOpen ? <X className='size-4' /> : <Menu className='size-4' />}
            </Button>
          </div>
        </div>
        {menuOpen && (
          <nav className='border-border bg-background border-t px-4 py-3 md:hidden' data-testid='portal-mobile-menu'>
            <div className='flex flex-wrap gap-2'>
              {navLinks.map((link) => (
                <a
                  key={link.href}
                  href={link.href}
                  onClick={() => setMenuOpen(false)}
                  className='border-border bg-card text-foreground rounded-full border px-3 py-1.5 text-xs font-medium'
                >
                  {link.label}
                </a>
              ))}
            </div>
            <div className='mt-3 flex gap-2 sm:hidden'>{authButtons}</div>
          </nav>
        )}
      </header>

      <section className='border-border relative overflow-hidden border-b'>
        <div className='vercel-grid-pattern pointer-events-none absolute inset-0 opacity-60' />
        <div className='vercel-mesh-hero pointer-events-none absolute inset-x-0 top-0 h-[560px]' />
        <div className='relative mx-auto max-w-[1360px] px-4 pt-16 pb-16 sm:px-6 sm:pt-24 sm:pb-24'>
          <div className='border-border bg-card/75 relative rounded-xl border backdrop-blur-sm'>
            <div className='mx-auto max-w-5xl px-5 py-10 text-center sm:px-10 sm:py-16'>
              <div className='border-border bg-background/90 text-muted-foreground mb-6 inline-flex max-w-full flex-wrap items-center justify-center gap-x-2 gap-y-1 rounded-full border px-3.5 py-1.5 text-xs'>
                <span className='font-mono tracking-wider uppercase'>{t('commercial.portal.badge')}</span>
                {canRegister && brand.welcome_credit_usd > 0 && (
                  <>
                    <span className='text-border hidden sm:inline'>|</span>
                    <span className='text-foreground font-medium'>
                      {t('commercial.auth.welcomeCreditBanner', { amount: formatUSD(brand.welcome_credit_usd * 1_000_000, 2) })}
                    </span>
                  </>
                )}
              </div>
              <h1 className='vercel-display-xl text-3xl text-balance sm:text-5xl lg:text-[52px]'>{tagline || displayName}</h1>
              {description && <p className='text-muted-foreground mx-auto mt-6 max-w-2xl text-base leading-7 sm:text-lg'>{description}</p>}
              <div className='mt-9 flex flex-wrap items-center justify-center gap-3'>
                <Button asChild size='lg' className='h-12 rounded-full px-7 text-[15px] font-medium'>
                  <Link to={primaryCta.to} data-testid='portal-primary-cta'>
                    {primaryCta.label}
                    <ArrowRight className='ml-1 size-4' />
                  </Link>
                </Button>
                <Button asChild size='lg' variant='outline' className='bg-card h-12 rounded-full px-7 text-[15px] font-medium'>
                  <a href='#pricing'>{t('commercial.portal.viewPricing')}</a>
                </Button>
              </div>
              <div className='border-border bg-background mx-auto mt-10 flex max-w-xl flex-col items-start gap-2 rounded-lg border px-4 py-3 text-left sm:flex-row sm:items-center sm:justify-between'>
                <div className='min-w-0'>
                  <div className='text-muted-foreground text-xs'>{t('commercial.portal.docs.baseUrlLabel')}</div>
                  <code className='mt-0.5 block font-mono text-sm font-medium break-all'>{base}/v1</code>
                </div>
                <CopyTextButton text={`${base}/v1`} className='text-muted-foreground hover:text-foreground shrink-0 px-2 py-1 text-xs font-medium' />
              </div>
            </div>
          </div>
        </div>
      </section>

      <section id='features' className='mx-auto max-w-[1360px] scroll-mt-20 px-4 py-20 sm:px-6 sm:py-24'>
        <div className='max-w-2xl'>
          <div className='text-muted-foreground font-mono text-xs tracking-wider uppercase'>{t('commercial.portal.features.eyebrow')}</div>
          <h2 className='vercel-display-lg mt-2 text-3xl sm:text-4xl'>{t('commercial.portal.features.title')}</h2>
          <p className='text-muted-foreground mt-3 text-base leading-7'>{t('commercial.portal.features.subtitle')}</p>
        </div>
        <div className='border-border bg-card mt-10 grid overflow-hidden rounded-xl border md:grid-cols-2'>
          {features.map((f, i) => (
            <div key={f.title} className={`border-border p-6 sm:p-8 ${i < 3 ? 'border-b' : ''} ${i === 2 ? 'md:border-b-0' : ''} ${i % 2 === 0 ? 'md:border-r' : ''}`}>
              <div className='border-border bg-background flex size-8 items-center justify-center rounded-md border'>
                <f.icon className='size-4' />
              </div>
              <h3 className='mt-5 text-lg font-semibold tracking-tight'>{f.title}</h3>
              <p className='text-muted-foreground mt-2 text-sm leading-6'>{f.desc}</p>
            </div>
          ))}
        </div>
      </section>

      {plans.length > 0 && (
        <section id='plans' className='border-border bg-card scroll-mt-20 border-y py-20 sm:py-24'>
          <div className='mx-auto max-w-[1360px] px-4 sm:px-6'>
            <div className='max-w-2xl'>
              <div className='text-muted-foreground font-mono text-xs tracking-wider uppercase'>{t('commercial.portal.pricing.plansEyebrow')}</div>
              <h2 className='vercel-display-lg mt-2 text-3xl sm:text-4xl'>{t('commercial.portal.pricing.plansTitle')}</h2>
              <p className='text-muted-foreground mt-3 text-base leading-7'>{t('commercial.portal.pricing.plansSubtitle')}</p>
            </div>
            <div className='mt-10 grid gap-6 md:grid-cols-2 lg:grid-cols-3'>
              {plans.map((plan) => {
                const days = plan.period_days || plan.duration_days;
                const quota = plan.period_quota_micro || plan.monthly_quota_micro;
                return (
                  <div key={plan.id} className='bg-background border-border flex flex-col justify-between rounded-xl border p-6 shadow-xs sm:p-8'>
                    <div>
                      <h3 className='text-xl font-semibold tracking-tight'>{isZh ? plan.name_zh || plan.name_en : plan.name_en || plan.name_zh}</h3>
                      <p className='text-muted-foreground mt-2 text-sm leading-6'>{isZh ? plan.desc_zh || plan.desc_en : plan.desc_en || plan.desc_zh}</p>
                      <div className='mt-6 flex items-baseline gap-1.5'>
                        <span className='text-4xl font-semibold tracking-tight tabular-nums'>{formatUSD(plan.price_micro, 2)}</span>
                        <span className='text-muted-foreground text-sm'>{t('commercial.billing.plans.perDays', { days })}</span>
                      </div>
                      {cnyPerUsd > 0 && (
                        <div className='text-muted-foreground mt-1 font-mono text-xs tabular-nums'>
                          ≈ {formatAmount(microToUSD(plan.price_micro), 'CNY', cnyPerUsd)}
                        </div>
                      )}
                      <dl className='border-border mt-6 space-y-3 border-t pt-6 text-sm'>
                        <div className='flex items-center justify-between gap-3'>
                          <dt className='text-muted-foreground'>{t('commercial.billing.plans.dailyQuota')}</dt>
                          <dd className='font-mono tabular-nums'>
                            {plan.daily_quota_micro > 0 ? formatUSD(plan.daily_quota_micro, 2) : t('commercial.billing.plans.noLimit')}
                          </dd>
                        </div>
                        <div className='flex items-center justify-between gap-3'>
                          <dt className='text-muted-foreground'>{t('commercial.billing.plans.periodQuota', { days })}</dt>
                          <dd className='font-mono tabular-nums'>{quota > 0 ? formatUSD(quota, 2) : t('commercial.billing.plans.noLimit')}</dd>
                        </div>
                        <div className='flex items-start justify-between gap-3'>
                          <dt className='text-muted-foreground shrink-0'>{t('commercial.billing.plans.models')}</dt>
                          <dd className='text-right font-mono text-xs break-words'>
                            {plan.allowed_models?.length ? plan.allowed_models.join(', ') : t('commercial.billing.plans.allModels')}
                          </dd>
                        </div>
                      </dl>
                    </div>
                    <Button asChild className='mt-8 h-11 w-full rounded-full text-sm font-medium'>
                      <Link to={hasToken ? '/billing' : canRegister ? '/sign-up' : '/sign-in'}>
                        {hasToken || canRegister ? t('commercial.portal.pricing.subscribeNow') : t('commercial.portal.signIn')}
                        <ArrowRight className='ml-1 size-4' />
                      </Link>
                    </Button>
                  </div>
                );
              })}
            </div>
          </div>
        </section>
      )}

      <PricingSection pricing={pricing} />

      <section id='docs' className='scroll-mt-20 border-y border-zinc-800 bg-[#0a0a0a] py-20 text-zinc-100 sm:py-24'>
        <div className='mx-auto max-w-[1360px] px-4 sm:px-6'>
          <div className='max-w-2xl'>
            <div className='font-mono text-xs tracking-wider text-zinc-400 uppercase'>{t('commercial.portal.docs.eyebrow')}</div>
            <h2 className='vercel-display-lg mt-2 text-3xl text-white sm:text-4xl'>{t('commercial.portal.docs.title')}</h2>
            <p className='mt-3 text-base leading-7 text-zinc-400'>{t('commercial.portal.docs.subtitle')}</p>
          </div>
          <Tabs defaultValue='openai' className='mt-8'>
            <TabsList className='h-auto flex-wrap gap-1 border border-zinc-800 bg-zinc-950 p-1'>
              {SNIPPET_TABS.map((tab) => (
                <TabsTrigger
                  key={tab}
                  value={tab}
                  className='rounded px-3 py-1.5 font-mono text-xs text-zinc-400 data-[state=active]:bg-zinc-100 data-[state=active]:text-zinc-950'
                >
                  {t(`commercial.portal.docs.tabs.${tab}`)}
                </TabsTrigger>
              ))}
            </TabsList>
            {SNIPPET_TABS.map((tab) => (
              <TabsContent key={tab} value={tab} className='mt-4'>
                <div className='overflow-hidden rounded-lg border border-zinc-800 bg-black'>
                  <div className='flex justify-end border-b border-zinc-800 px-3 py-2'>
                    <CopyTextButton text={code[tab]} className='px-2 py-1 font-mono text-xs text-zinc-300 hover:bg-zinc-800 hover:text-white' />
                  </div>
                  <pre className='overflow-x-auto p-5 font-mono text-[13px] leading-6 text-zinc-200'>{code[tab]}</pre>
                </div>
              </TabsContent>
            ))}
          </Tabs>
          <p className='mt-4 text-xs text-zinc-500'>{t('commercial.portal.docs.modelNote')}</p>
        </div>
      </section>

      <footer className='bg-background py-14'>
        <div className='mx-auto max-w-[1360px] px-4 sm:px-6'>
          <div className='grid gap-8 sm:grid-cols-2 lg:grid-cols-4'>
            <div className='space-y-3'>
              <div className='flex items-center gap-2'>
                <BrandLogo brandLogo={brand.brand_logo_url} className='size-5' />
                <span className='text-sm font-semibold tracking-tight'>{displayName}</span>
              </div>
              {tagline && <p className='text-muted-foreground text-xs leading-5'>{tagline}</p>}
            </div>
            <div>
              <div className='text-foreground text-xs font-medium'>{t('commercial.portal.footer.product')}</div>
              <ul className='text-muted-foreground mt-3 space-y-2 text-xs'>
                {navLinks.map((link) => (
                  <li key={link.href}>
                    <a href={link.href} className='hover:text-foreground transition-colors'>
                      {link.label}
                    </a>
                  </li>
                ))}
                {docsUrl && (
                  <li>
                    <a href={docsUrl} target='_blank' rel='noopener noreferrer' className='hover:text-foreground transition-colors'>
                      {t('commercial.portal.footer.docs')}
                    </a>
                  </li>
                )}
              </ul>
            </div>
            <div>
              <div className='text-foreground text-xs font-medium'>{t('commercial.portal.footer.legal')}</div>
              <ul className='text-muted-foreground mt-3 space-y-2 text-xs'>
                {legalLinks.map((link) => (
                  <li key={link.to}>
                    <Link to={link.to} className='hover:text-foreground transition-colors'>
                      {link.label}
                    </Link>
                  </li>
                ))}
              </ul>
            </div>
            <div>
              <div className='text-foreground text-xs font-medium'>{t('commercial.portal.footer.console')}</div>
              <ul className='text-muted-foreground mt-3 space-y-2 text-xs'>
                {hasToken ? (
                  <li>
                    <Link to='/billing' className='hover:text-foreground transition-colors'>
                      {t('commercial.portal.openConsole')}
                    </Link>
                  </li>
                ) : (
                  <>
                    <li>
                      <Link to='/sign-in' className='hover:text-foreground transition-colors'>
                        {t('commercial.portal.signIn')}
                      </Link>
                    </li>
                    {canRegister && (
                      <li>
                        <Link to='/sign-up' className='hover:text-foreground transition-colors'>
                          {t('commercial.portal.signUp')}
                        </Link>
                      </li>
                    )}
                  </>
                )}
                {supportUrl && (
                  <li>
                    <a href={supportUrl} target='_blank' rel='noopener noreferrer' className='hover:text-foreground transition-colors'>
                      {t('commercial.portal.footer.help')}
                    </a>
                  </li>
                )}
                {supportEmail && (
                  <li className='break-all'>
                    <a href={`mailto:${supportEmail}`} className='hover:text-foreground transition-colors'>
                      {t('commercial.portal.footer.support')}: {supportEmail}
                    </a>
                  </li>
                )}
              </ul>
            </div>
          </div>
          {(site.data?.icp_number || site.data?.police_record_number) && (
            <div className='border-border text-muted-foreground mt-10 flex flex-wrap justify-center gap-x-6 gap-y-2 border-t pt-6 text-xs' data-testid='portal-filings'>
              {site.data.icp_number && (
                <a href='https://beian.miit.gov.cn/' target='_blank' rel='noopener noreferrer' className='hover:text-foreground transition-colors'>
                  {site.data.icp_number}
                </a>
              )}
              {site.data.police_record_number &&
                (site.data.police_record_url ? (
                  <a href={site.data.police_record_url} target='_blank' rel='noopener noreferrer' className='hover:text-foreground transition-colors'>
                    {site.data.police_record_number}
                  </a>
                ) : (
                  <span>{site.data.police_record_number}</span>
                ))}
            </div>
          )}
        </div>
      </footer>
    </div>
  );
}
