// 职责: 查询系统是否已初始化，并提交首个管理员账号（带初始化令牌）。
// 关联文件:
//   frontend/src/lib/api-client.ts
//   frontend/src/components/initialization-guard.tsx
//   frontend/src/features/auth/initialization/components/initialization-form.tsx
// 注意事项:
//   成功或「已初始化」后要把 systemStatus 缓存改成已初始化，否则 InitializationGuard 会把登录页又送回 /initialization。
//   403 是令牌错误、400 "System is already initialized" 是别人已完成初始化：两者都由表单单独提示。
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useRouter } from '@tanstack/react-router';
import { toast } from 'sonner';
import { systemApi } from '@/lib/api-client';
import i18n from '@/lib/i18n';
import { apiErrorInfo } from '@/features/commercial/errors';

export interface SystemStatus {
  isInitialized: boolean;
}

export interface InitializeSystemInput {
  ownerEmail: string;
  ownerPassword: string;
  ownerFirstName: string;
  ownerLastName: string;
  brandName: string;
  preferLanguage?: string;
  initToken: string;
}

export interface InitializeSystemPayload {
  success: boolean;
  message: string;
}

const SYSTEM_STATUS_KEY = ['systemStatus'];

export function useSystemStatus() {
  return useQuery({
    queryKey: SYSTEM_STATUS_KEY,
    queryFn: async (): Promise<SystemStatus> => {
      return await systemApi.getStatus();
    },
    retry: 1, // Allow one retry to handle network hiccups on first load
    retryDelay: 500, // Wait 500ms before retry
    refetchOnWindowFocus: false,
    staleTime: 5 * 60 * 1000, // Consider data fresh for 5 minutes
  });
}

/** The backend answers 400 with this message when someone else finished the setup first. */
export function isAlreadyInitialized(error: unknown): boolean {
  const { status, body } = apiErrorInfo(error);
  return status === 400 && body.message === 'System is already initialized';
}

export function useInitializeSystem() {
  const router = useRouter();
  const queryClient = useQueryClient();
  const leaveForSignIn = () => {
    queryClient.setQueryData<SystemStatus>(SYSTEM_STATUS_KEY, { isInitialized: true });
    router.navigate({ to: '/sign-in' });
  };

  return useMutation({
    mutationFn: async ({ initToken, ...input }: InitializeSystemInput): Promise<InitializeSystemPayload> => {
      return await systemApi.initialize(input, initToken.trim());
    },
    onSuccess: (data) => {
      if (data.success) {
        toast.success(i18n.t('commercial.auth.init.success'));
        leaveForSignIn();
      } else {
        toast.error(i18n.t('commercial.auth.init.failed'));
      }
    },
    onError: (error) => {
      if (isAlreadyInitialized(error)) {
        toast.info(i18n.t('commercial.auth.init.alreadyInitialized'));
        leaveForSignIn();
        return;
      }
      // 403 (wrong token) is shown next to the token field by the form.
      if (apiErrorInfo(error).status !== 403) {
        toast.error(i18n.t('commercial.auth.init.failed'));
      }
    },
  });
}
