// 职责: 定义账户与安全页路由 (/account)。
// 关联文件:
//   frontend/src/features/commercial/account/index.tsx
import { createFileRoute } from '@tanstack/react-router';
import AccountPage from '@/features/commercial/account';

export const Route = createFileRoute('/_authenticated/account/')({
  component: AccountPage,
});
