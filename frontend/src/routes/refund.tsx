// 职责: 定义公开退款政策路由 (/refund)。
// 关联文件:
//   frontend/src/features/commercial/legal/index.tsx

import { createFileRoute } from '@tanstack/react-router';
import { LegalDocumentPage } from '@/features/commercial/legal';

export const Route = createFileRoute('/refund')({
  component: () => <LegalDocumentPage slug='refund' />,
});
