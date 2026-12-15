// 职责: 有未保存或只显示一次的内容时，拦住站内跳转、刷新和关闭标签页，并弹确认框让用户决定是否离开。
// 关联文件:
//   frontend/src/components/confirm-dialog.tsx
//   frontend/src/features/commercial/account/mfa-section.tsx
//   frontend/src/features/commercial/admin/settings-tab.tsx
//   frontend/src/features/commercial/admin/legal-tab.tsx
//   frontend/src/locales/en/base.json
//   frontend/src/locales/zh-CN/base.json
// 注意事项:
//   刷新和关闭标签页只能用浏览器自带的确认框，文案由浏览器决定。
//   运营后台切换标签页是改 ?tab= 的路由跳转，也会被拦下；同一页面里的切换（比如换文档）要调用方自己确认。
import { useBlocker } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { ConfirmDialog } from '@/components/confirm-dialog';

// Module level, so the blocker is not registered again on every render.
const blockAll = () => true;

interface LeaveGuardProps {
  when: boolean;
  title: string;
  desc: string;
  confirmText?: string;
}

export function LeaveGuard({ when, title, desc, confirmText }: LeaveGuardProps) {
  const { t } = useTranslation();
  const blocker = useBlocker({ shouldBlockFn: blockAll, enableBeforeUnload: true, disabled: !when, withResolver: true });

  return (
    <ConfirmDialog
      open={blocker.status === 'blocked'}
      onOpenChange={(open) => !open && blocker.reset?.()}
      title={title}
      desc={desc}
      cancelBtnText={t('common.leaveGuard.stay')}
      confirmText={confirmText ?? t('common.leaveGuard.leave')}
      destructive
      handleConfirm={() => blocker.proceed?.()}
    />
  );
}
