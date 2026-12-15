// 职责: 定义公开合理使用政策路由 (/acceptable-use)。
// 关联文件:
//   frontend/src/features/commercial/legal/index.tsx

import { createFileRoute } from '@tanstack/react-router';
import { LegalDocumentPage } from '@/features/commercial/legal';

export const Route = createFileRoute('/acceptable-use')({
  component: () => <LegalDocumentPage slug='acceptable_use' />,
});
