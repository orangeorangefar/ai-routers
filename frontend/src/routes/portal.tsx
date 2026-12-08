// 职责: 定义公开商业门户、实时价格表与快速接入文档页路由 (/portal)。
// 关联文件:
//   frontend/src/features/commercial/portal/index.tsx

import { createFileRoute } from '@tanstack/react-router';
import CommercialPortal from '@/features/commercial/portal';

export const Route = createFileRoute('/portal')({
  component: CommercialPortal,
});
