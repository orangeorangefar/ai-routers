// 职责: 提供商业化自主品牌的默认配置、运行时拉取 Hook 与多语言品牌名解析工具。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/components/layout/app-header.tsx
//   frontend/src/features/auth/auth-layout.tsx
//   frontend/src/routes/__root.tsx
// 注意事项:
//   默认值只在后端品牌接口返回前顶替显示：不要在这里写客服邮箱、域名或赠送额度，免得加载期间展示不存在的承诺。
//   标语和简介按界面语言取中文或英文字段；接口返回空串就是运营方清空了，不展示，也不回落到默认文案或另一种语言。
//   默认标语和简介与 internal/commercial/config.go 的默认值一致，只写能兑现的内容。

import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { commercialPublicApi, type PublicBrandInfo } from '@/features/commercial/api';

export const DEFAULT_BRAND: PublicBrandInfo = {
  brand_name: 'AI Routers',
  brand_name_zh: 'AI Routers',
  brand_tagline: 'One API key for many model providers.',
  brand_tagline_zh: '一个 API Key 接入多家大模型。',
  brand_description:
    'One API key for OpenAI, Claude, Gemini, DeepSeek and more, compatible with the SDKs you already use. Requests can be routed and retried across upstream channels, and each call reserves funds before it runs and is settled on actual usage.',
  brand_description_zh:
    '一个 API Key 调用 OpenAI、Claude、Gemini、DeepSeek 等模型，兼容现有 SDK。请求可以在多个上游渠道之间路由和重试；每次调用前预留额度，完成后按实际用量结算。',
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
  // Blank is the operator's choice ("blank items are not shown"): no default copy, no copy in the other language.
  const tagline = isZh ? data.brand_tagline_zh : data.brand_tagline;
  const description = isZh ? data.brand_description_zh : data.brand_description;
  const apiBaseUrl = data.public_api_base_url || (typeof window !== 'undefined' ? window.location.origin : '');
  // The backend only saves http(s) addresses; checked again because it ends up in an href.
  const docsUrl = data.docs_url && /^https?:\/\//i.test(data.docs_url) ? data.docs_url : undefined;

  return {
    ...query,
    brand: data,
    isZh,
    displayName,
    tagline,
    description,
    apiBaseUrl,
    docsUrl,
  };
}
