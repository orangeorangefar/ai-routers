// 职责: 读取公开的账户配置（注册模式、邮箱验证、找回密码、Turnstile），供登录、注册、找回密码与官网共用。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/auth/sign-up/components/sign-up-form.tsx
//   frontend/src/features/commercial/portal/index.tsx
// 注意事项:
//   商业化关闭时后端返回 closed 且全部关闭，不要再用本地默认值猜测成 open。
import { useQuery } from '@tanstack/react-query';
import { commercialPublicApi } from '@/features/commercial/api';

export const AUTH_CONFIG_QUERY_KEY = ['commercial', 'auth-config'] as const;

export function useAuthConfig() {
  return useQuery({
    queryKey: AUTH_CONFIG_QUERY_KEY,
    queryFn: () => commercialPublicApi.getAuthConfig(),
    staleTime: 60_000,
  });
}
