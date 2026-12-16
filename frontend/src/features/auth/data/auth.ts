import { useEffect } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useRouter } from '@tanstack/react-router';
import { pickFallbackNavUrl } from '@/config/nav-items';
import { graphqlRequest } from '@/gql/graphql';
import { ME_QUERY } from '@/gql/users';
import { toast } from 'sonner';
import { useAuthStore, setTokenToStorage, removeTokenFromStorage } from '@/stores/authStore';
import { AuthUser } from '@/stores/authStore';
import { useProjectStore } from '@/stores/projectStore';
import { getHiddenNavItems } from '@/stores/sidebarPrefsStore';
import { authApi } from '@/lib/api-client';
import i18n from '@/lib/i18n';
import { isProjectSelectionValid } from '@/lib/project-membership';
import { consumeOIDCRedirect, getSafeRedirect, storeOIDCRedirect } from '@/lib/auth-redirect';
import { landingPathAfterSignIn } from '@/hooks/use-tenant';

export interface SignInInput {
  email: string;
  password: string;
  /** Second step: a code from the authenticator app, or one recovery code. */
  totp_code?: string;
  recovery_code?: string;
  turnstile_token?: string;
}

interface MeResponse {
  me: AuthUser;
}

export function useMe(enabled = true) {
  const { setUser } = useAuthStore((state) => state.auth);
  const accessToken = useAuthStore((state) => state.auth.accessToken);

  const query = useQuery({
    // Keying by token keeps account switches (including the 401-expiry path,
    // which doesn't clear the query cache) from reusing another account's
    // cached memberships.
    queryKey: ['me', accessToken],
    queryFn: async () => {
      const data = await graphqlRequest<MeResponse>(ME_QUERY);
      return data.me;
    },
    enabled: enabled && !!accessToken,
    retry: false,
  });

  // Update auth store when data changes
  useEffect(() => {
    if (query.data) {
      const userLanguage = query.data.preferLanguage || 'en';

      // The selected project is persisted per browser, but only valid for the
      // user it belonged to. Drop any project the current user is not a member
      // of so a stale selection from a previous account is never sent to the
      // server as X-Project-ID.
      const { selectedProjectId, clearSelectedProjectId } = useProjectStore.getState();
      if (!isProjectSelectionValid(query.data, selectedProjectId)) {
        clearSelectedProjectId();
      }

      setUser(query.data);

      // Initialize i18n with user's preferred language
      if (userLanguage !== i18n.language) {
        i18n.changeLanguage(userLanguage);
      }
    }
  }, [query.data, setUser]);

  return query;
}

export function useSignIn(redirect?: string) {
  const { setUser, setAccessToken } = useAuthStore((state) => state.auth);
  const router = useRouter();

  return useMutation({
    mutationFn: async (input: SignInInput) => {
      return await authApi.signIn(input);
    },
    onSuccess: (data) => {
      // Store token in localStorage
      setTokenToStorage(data.token);

      const userLanguage = data.user.preferLanguage || 'en';

      // Update auth store
      setAccessToken(data.token);
      setUser(data.user);

      // Do not clear the persisted project here: the AuthGuard gates
      // project-scoped queries until the selected project is validated
      // against this user's memberships (useMe clears it when stale), so a
      // returning user keeps their last selection while another account's
      // stale selection can never leak into a request.
      // Initialize i18n with user's preferred language
      if (userLanguage !== i18n.language) {
        i18n.changeLanguage(userLanguage);
      }

      toast.success(i18n.t('common.success.signedIn'));

      // Return to the page that triggered the sign-in, if any.
      consumeOIDCRedirect();
      const safeRedirect = getSafeRedirect(redirect);
      if (safeRedirect) {
        router.history.push(safeRedirect);
        return;
      }

      // Redirect based on user role, skipping routes the user hid from the sidebar.
      // Owners go to the dashboard, commercial tenants to billing, other users to the playground.
      void landingPathAfterSignIn(data.user).then((baseRedirectPath) => {
        const redirectPath = pickFallbackNavUrl(baseRedirectPath, getHiddenNavItems(), data.user.isOwner);
        router.navigate({ to: redirectPath });
      });
    },
    // The sign-in form shows every error inline (two-factor step, lockout countdown, wrong password);
    // this also keeps the default mutation toast away.
    onError: () => {},
  });
}

export function useSignOut() {
  const { reset } = useAuthStore((state) => state.auth);
  const router = useRouter();
  const queryClient = useQueryClient();

  return () => {
    // Clear token from localStorage
    removeTokenFromStorage();

    // Clear auth store
    reset();

    queryClient.clear();

    toast.success(i18n.t('common.success.signedOut'));

    // Redirect to sign in page
    router.navigate({ to: '/sign-in' });
  };
}

export function useOIDCProviders() {
  return useQuery({
    queryKey: ['oidc-providers'],
    queryFn: async () => {
      const response = await authApi.getOIDCProviders();
      return response.data || [];
    },
    staleTime: 5 * 60 * 1000, // 5 minutes
    retry: 1,
  });
}

export function useOIDCAuthorize(redirect?: string) {
  return useMutation({
    mutationFn: async (providerId: string) => {
      return await authApi.getOIDCAuthorizeURL(providerId);
    },
    onSuccess: (response) => {
      if (response && response.data && response.data.url) {
        storeOIDCRedirect(redirect);
        window.location.href = response.data.url;
      } else {
        toast.error(i18n.t('auth.signIn.oidc.invalidUrl'));
      }
    },
    onError: (error: unknown) => {
      toast.error(i18n.t('auth.signIn.oidc.startFailed'), { description: error instanceof Error ? error.message : undefined });
    },
  });
}

export interface OIDCExchangeInput {
  code?: string;
  mfa_token?: string;
  totp_code?: string;
  recovery_code?: string;
}

export function useOIDCExchange(options?: { onMfaRequired?: (mfaToken: string, invalid: boolean) => void; onError?: (error: unknown) => void }) {
  const { setUser, setAccessToken } = useAuthStore((state) => state.auth);
  const router = useRouter();

  return useMutation({
    mutationFn: async (input: string | OIDCExchangeInput) => {
      return await authApi.exchangeOIDCCode(input);
    },
    onSuccess: (response) => {
      const data = response.data;

      // Store token in localStorage
      setTokenToStorage(data.token);

      const userLanguage = data.user.preferLanguage || 'en';

      // Update auth store
      setAccessToken(data.token);
      setUser(data.user);

      // Do not clear the persisted project here: the AuthGuard gates
      // project-scoped queries until the selected project is validated
      // against this user's memberships (useMe clears it when stale), so a
      // returning user keeps their last selection while another account's
      // stale selection can never leak into a request.
      // Initialize i18n with user's preferred language
      if (userLanguage !== i18n.language) {
        i18n.changeLanguage(userLanguage);
      }

      toast.success(i18n.t('common.success.signedIn'));

      const safeRedirect = consumeOIDCRedirect();
      if (safeRedirect) {
        router.history.push(safeRedirect);
        return;
      }

      // Redirect based on user role
      void landingPathAfterSignIn(data.user).then((redirectPath) => router.navigate({ to: redirectPath }));
    },
    onError: (error: unknown) => {
      const resp = error && typeof error === 'object' && 'response' in error ? (error as { response?: unknown }).response : null;
      const body = resp && typeof resp === 'object' ? (resp as Record<string, unknown>) : null;
      const nested = body?.error && typeof body.error === 'object' ? (body.error as Record<string, unknown>) : null;
      const code = typeof body?.code === 'string' ? body.code : typeof nested?.code === 'string' ? nested.code : '';
      const mfaToken = typeof body?.mfa_token === 'string' ? body.mfa_token : '';
      if ((code === 'mfa_required' || code === 'mfa_invalid') && options?.onMfaRequired) {
        options.onMfaRequired(mfaToken, code === 'mfa_invalid');
        return;
      }
      if (options?.onError) {
        options.onError(error);
        return;
      }
      toast.error(i18n.t('auth.signIn.oidc.failed'), { description: error instanceof Error ? error.message : undefined });
      router.navigate({ to: '/sign-in', search: { redirect: consumeOIDCRedirect() } });
    },
  });
}
