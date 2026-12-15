// 职责: 探测商业模式是否开启，给出当前用户是否租户、首页和登录落地页，供导航、首页跳转和成本展示使用。
// 关联文件:
//   frontend/src/lib/tenant.ts
//   frontend/src/lib/api-client.ts
//   frontend/src/stores/authStore.ts
//   internal/commercial/handlers_mfa.go
//   internal/commercial/service_accounts.go
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   后端没有公开的商业开关字段。登录后用 GET /admin/commercial/mfa 判断：只有商业关闭时它回 404 mfa_unavailable。
//   访客只能看 /commercial/public/auth-config：商业关闭时 registration_mode 固定为 closed。
//   不要从这里导入 features/auth/data/auth.ts，那边要调用 landingPathAfterSignIn，会形成循环依赖。
import { useQuery } from '@tanstack/react-query';
import { useAuthStore, type AuthUser } from '@/stores/authStore';
import { apiRequest } from '@/lib/api-client';
import { homePathFor, isTenantUser, landingPathFor, type HomePath } from '@/lib/tenant';

// true/false once known; throws on errors that say nothing about the mode (network, 5xx).
export async function fetchCommercialEnabled(): Promise<boolean> {
  try {
    await apiRequest('/admin/commercial/mfa', { requireAuth: true });
    return true;
  } catch (error) {
    const { status, response } = error as { status?: number; response?: { code?: unknown } };
    if (status === 404 && response?.code === 'mfa_unavailable') {
      return false;
    }
    throw error;
  }
}

// Whether a signed-out visitor should see the storefront. Any failure keeps the upstream sign-in page.
export async function fetchStorefrontOpen(): Promise<boolean> {
  try {
    const config = await apiRequest<{ registration_mode?: string }>('/commercial/public/auth-config');
    return Boolean(config.registration_mode) && config.registration_mode !== 'closed';
  } catch {
    return false;
  }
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
  const signedIn = Boolean(useAuthStore((state) => state.auth.accessToken));
  return useQuery({
    queryKey: ['commercial', 'enabled-probe'],
    queryFn: fetchCommercialEnabled,
    enabled: signedIn,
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
