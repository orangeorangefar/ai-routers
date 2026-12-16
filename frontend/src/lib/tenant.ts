// 职责: 从公开 auth-config 读出商业开关，判定商业模式下的租户（自助注册用户），并给出各类用户的首页、登录落地页，以及按租户和商业开关隐藏的导航项。
// 关联文件:
//   frontend/src/hooks/use-tenant.ts
//   frontend/src/hooks/useRoutePermissions.ts
//   frontend/src/features/auth/data/auth.ts
//   internal/commercial/cost_visibility.go
//   internal/commercial/service_accounts.go
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   租户判定与后端 HideUpstreamCost 保持一致：非 Owner，且系统级权限里没有 *、read_channels、read_dashboard。
//   只按权限判断，不能按邮箱、用户 ID 或项目名判断。
//   本文件不能使用 @/ 别名导入，node --test 直接加载它。

export interface TenantUserLike {
  isOwner?: boolean;
  scopes?: readonly string[] | null;
}

export type HomePath = '/' | '/billing' | '/project/playground';

// GET /commercial/public/auth-config answers with commercial mode off too; only this flag tells the mode.
export interface PublicAuthConfig {
  commercial_enabled?: boolean;
}

// Commercial mode as the public auth config reports it. Visitors get the storefront whenever it is on, whatever the
// registration mode: with sign-up closed the storefront leads to sign-in.
export function commercialEnabledFrom(config: PublicAuthConfig | null | undefined): boolean {
  return config?.commercial_enabled === true;
}

// Project pages a tenant does not need: prompt management, tracing and project membership.
// They stay reachable by URL; only the navigation hides them.
export const TENANT_HIDDEN_NAV_URLS: readonly string[] = [
  '/project/prompts',
  '/project/traces',
  '/project/threads',
  '/project/users',
  '/project/roles',
];

// Commercial pages: hidden from the navigation when the commercial module is off, where their APIs answer 404.
export const COMMERCIAL_NAV_URLS: readonly string[] = ['/billing', '/commercial'];

function hasSystemScope(user: TenantUserLike, scope: string): boolean {
  const scopes = user.scopes ?? [];
  return scopes.includes('*') || scopes.includes(scope);
}

// Whether the backend masks upstream cost for this user once commercial mode is on.
export function hidesUpstreamCost(user: TenantUserLike | null | undefined): boolean {
  if (!user || user.isOwner) {
    return false;
  }
  return !hasSystemScope(user, 'read_channels') && !hasSystemScope(user, 'read_dashboard');
}

// `commercialEnabled` is undefined while unknown; an unknown mode keeps upstream behaviour.
export function isTenantUser(user: TenantUserLike | null | undefined, commercialEnabled: boolean | null | undefined): boolean {
  return commercialEnabled === true && hidesUpstreamCost(user);
}

// Where to send a user right after sign-in. Owners and upstream roles keep the upstream landing.
export function landingPathFor(user: TenantUserLike, commercialEnabled: boolean | null | undefined): HomePath {
  if (user.isOwner) {
    return '/';
  }
  return isTenantUser(user, commercialEnabled) ? '/billing' : '/project/playground';
}

// The page the header logo and "/" lead to: the dashboard for those allowed to see it.
export function homePathFor(user: TenantUserLike, commercialEnabled: boolean | null | undefined): HomePath {
  if (user.isOwner || hasSystemScope(user, 'read_dashboard')) {
    return '/';
  }
  return landingPathFor(user, commercialEnabled);
}
