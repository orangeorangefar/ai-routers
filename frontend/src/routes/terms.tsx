// 职责: 定义公开服务条款路由 (/terms)。
// 关联文件:
//   frontend/src/features/commercial/legal/index.tsx

import { createFileRoute } from '@tanstack/react-router';
import { LegalDocumentPage } from '@/features/commercial/legal';

export const Route = createFileRoute('/terms')({
  component: () => <LegalDocumentPage kind='terms' />,
});
