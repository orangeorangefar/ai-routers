// 职责: 定义公开隐私政策路由 (/privacy)。
// 关联文件:
//   frontend/src/features/commercial/legal/index.tsx

import { createFileRoute } from '@tanstack/react-router';
import { LegalDocumentPage } from '@/features/commercial/legal';

export const Route = createFileRoute('/privacy')({
  component: () => <LegalDocumentPage kind='privacy' />,
});
