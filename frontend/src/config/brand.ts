// 职责: 提供商业化自主品牌的默认配置、运行时拉取 Hook 与多语言品牌名解析工具。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/components/layout/app-header.tsx
//   frontend/src/features/auth/auth-layout.tsx
//   frontend/src/routes/__root.tsx
// 注意事项:
//   默认值只在后端品牌接口返回前顶替显示：不要在这里写客服邮箱、域名或赠送额度，免得加载期间展示不存在的承诺。

import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { commercialPublicApi, type PublicBrandInfo } from '@/features/commercial/api';

export const DEFAULT_BRAND: PublicBrandInfo = {
  brand_name: 'AI Routers',
  brand_name_zh: 'AI Routers',
  brand_tagline: 'Route every AI model on one unified cloud.',
  brand_tagline_zh: '一个统一入口，路由所有主流 AI 模型。',
  brand_description:
    'One API key for OpenAI, Claude, Gemini, and DeepSeek — built with adaptive latency routing, three-state circuit breaking, atomic billing, and full observability.',
  brand_description_zh:
    '一个 API Key 接入 OpenAI、Claude、Gemini 与 DeepSeek 全系模型，内置自适应延迟路由、三态熔断、原子计费与全链路观测。',
  brand_logo_url: '',
  // Contact details and the welcome credit are shown only once the backend reports them.
  support_email: '',
  public_api_base_url: '',
  allow_self_registration: true,
  default_currency: 'CNY',
  cny_per_usd: 7.2,
  welcome_credit_usd: 0,
};

export function usePublicBrand() {
  const { i18n } = useTranslation();
  const query = useQuery({
    queryKey: ['commercial', 'public-brand'],
    queryFn: () => commercialPublicApi.getBrand(),
    staleTime: 60_000,
    retry: 1,
  });

  const data = query.data ?? DEFAULT_BRAND;
  const isZh = (i18n.resolvedLanguage || i18n.language || '').toLowerCase().startsWith('zh');

  const displayName = (isZh && data.brand_name_zh ? data.brand_name_zh : data.brand_name) || DEFAULT_BRAND.brand_name;
  const tagline = (isZh && data.brand_tagline_zh ? data.brand_tagline_zh : data.brand_tagline) || DEFAULT_BRAND.brand_tagline;
  const description =
    (isZh && data.brand_description_zh ? data.brand_description_zh : data.brand_description) || DEFAULT_BRAND.brand_description;
  const apiBaseUrl = data.public_api_base_url || (typeof window !== 'undefined' ? window.location.origin : '');

  return {
    ...query,
    brand: data,
    isZh,
    displayName,
    tagline,
    description,
    apiBaseUrl,
  };
}
