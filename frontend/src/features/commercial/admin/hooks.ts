// 职责: 运营后台各标签页共用的非组件工具：后端错误转成中英文提示、时间格式化、刷新缓存与浏览器下载。
// 关联文件:
//   frontend/src/features/commercial/admin/utils.ts
//   frontend/src/features/commercial/admin/shared.tsx
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   有 code 的错误按 commercialAdmin.errors.<code> 翻译；没有 code 的按状态码给标题，后端原文放进描述，不丢细节。
import { useCallback } from 'react';
import { format } from 'date-fns';
import { useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { errorInfo } from './utils';

export function formatTime(iso: string | null | undefined): string {
  if (!iso) return '-';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '-' : format(d, 'yyyy-MM-dd HH:mm');
}

export function downloadBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

/** Localized title and the server's own words for an error from adminApi. */
export function useAdminErrors() {
  const { t, i18n } = useTranslation();

  const describe = useCallback(
    (e: unknown): { title: string; detail?: string } => {
      const info = errorInfo(e);
      const codeKey = info.code && `commercialAdmin.errors.${info.code}`;
      let title: string;
      if (codeKey && i18n.exists(codeKey)) title = t(codeKey);
      else if (info.status === 0) title = t('commercialAdmin.errors.network');
      else if (info.status === 403) title = t('commercialAdmin.errors.forbidden');
      else if (info.status === 404) title = t('commercialAdmin.errors.not_found');
      else if (info.status === 409) title = t('commercialAdmin.errors.conflict');
      else if (info.status >= 500) title = t('commercialAdmin.errors.server');
      else title = t('commercialAdmin.errors.invalid_input');
      return { title, detail: info.message && info.message !== title ? info.message : undefined };
    },
    [t, i18n]
  );

  const toastError = useCallback(
    (e: unknown, context?: string) => {
      const { title, detail } = describe(e);
      toast.error(context ? `${context}: ${title}` : title, { description: detail });
    },
    [describe]
  );

  return { describe, toastError };
}

/** Refetches every admin query and the public commercial data an admin change can affect. */
export function useRefreshAdmin() {
  const queryClient = useQueryClient();
  return useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: ['commercial-admin'] });
    void queryClient.invalidateQueries({ queryKey: ['commercial'] });
  }, [queryClient]);
}
