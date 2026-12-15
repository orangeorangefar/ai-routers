// 职责: 探测商业模式是否开启，给出当前用户是否租户、首页和登录落地页，供导航、首页跳转和成本展示使用。
// 关联文件:
//   frontend/src/lib/tenant.ts
//   frontend/src/features/auth/data/auth-config.ts
//   frontend/src/stores/authStore.ts
//   internal/commercial/service_accounts.go
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   访客和登录用户都从公开的 GET /commercial/public/auth-config 读商业开关 commercial_enabled；
//   这个接口商业关闭时也回 200，所以不能按状态码判断。
//   useCommercialEnabled 与登录、注册、官网的 useAuthConfig 共用 AUTH_CONFIG_QUERY_KEY，只是用 select 取开关，
//   两边的 queryFn 必须拿同一份完整 auth-config。
//   不要从这里导入 features/auth/data/auth.ts，那边要调用 landingPathAfterSignIn，会形成循环依赖。
import { useQuery } from '@tanstack/react-query';
import { useAuthStore, type AuthUser } from '@/stores/authStore';
import { commercialEnabledFrom, homePathFor, isTenantUser, landingPathFor, type HomePath } from '@/lib/tenant';
import { AUTH_CONFIG_QUERY_KEY } from '@/features/auth/data/auth-config';
import { commercialPublicApi } from '@/features/commercial/api';

// true/false once known; throws when the public auth config cannot be read (network, 5xx).
export async function fetchCommercialEnabled(): Promise<boolean> {
  return commercialEnabledFrom(await commercialPublicApi.getAuthConfig());
}

// Whether a signed-out visitor should see the storefront. Any failure keeps the upstream sign-in page.
export async function fetchStorefrontOpen(): Promise<boolean> {
  return fetchCommercialEnabled().catch(() => false);
}

// Never throws: an unknown mode falls back to the upstream landing.
export async function landingPathAfterSignIn(user: Pick<AuthUser, 'isOwner' | 'scopes'>): Promise<HomePath> {
  if (user.isOwner) {
    return '/';
  }
  const enabled = await fetchCommercialEnabled().catch(() => undefined);
  return landingPathFor(user, enabled);
}

export function useCommercialEnabled() {
  return useQuery({
    queryKey: AUTH_CONFIG_QUERY_KEY,
    queryFn: () => commercialPublicApi.getAuthConfig(),
    select: commercialEnabledFrom,
    staleTime: 10 * 60_000,
    retry: 1,
  });
}

export interface TenantState {
  // Undefined until the commercial probe settles.
  commercialEnabled: boolean | undefined;
  isTenant: boolean;
  // Undefined while the probe is still deciding between the billing page and the playground.
  homePath: HomePath | undefined;
}

export function useTenant(): TenantState {
  const user = useAuthStore((state) => state.auth.user);
  const probe = useCommercialEnabled();
  const commercialEnabled = probe.isError ? false : probe.data;
  const settled = probe.isError || probe.data !== undefined;

  if (!user) {
    return { commercialEnabled, isTenant: false, homePath: undefined };
  }
  const home = homePathFor(user, commercialEnabled);
  return {
    commercialEnabled,
    isTenant: isTenantUser(user, commercialEnabled),
    // '/' never depends on the probe; the other homes do.
    homePath: home === '/' || settled ? home : undefined,
  };
}
