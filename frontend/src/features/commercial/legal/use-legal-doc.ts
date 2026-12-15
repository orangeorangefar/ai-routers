// 职责: 按界面语言读取公开法律文档（服务条款、隐私政策、退款政策、合理使用），法律页面与注册表单共用缓存。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/legal/index.tsx
//   frontend/src/features/auth/sign-up/components/sign-up-form.tsx
// 注意事项:
//   注册时后端按 preferLanguage（zh* 为 zh，其余为 en）比对条款版本，这里的 locale 必须用同一规则。
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { commercialPublicApi, type LegalSlug } from '../api';
import { apiErrorInfo } from '../errors';

export function legalLocale(language: string | undefined): 'zh' | 'en' {
  return language?.toLowerCase().startsWith('zh') ? 'zh' : 'en';
}

export const LEGAL_QUERY_KEY = ['commercial', 'legal'] as const;

export function useLegalDoc(slug: LegalSlug) {
  const { i18n } = useTranslation();
  const locale = legalLocale(i18n.language);
  return useQuery({
    queryKey: [...LEGAL_QUERY_KEY, slug, locale],
    queryFn: () => commercialPublicApi.getLegalDoc(slug, locale),
    staleTime: 5 * 60_000,
    retry: (count, error) => apiErrorInfo(error).status !== 404 && count < 2,
  });
}
