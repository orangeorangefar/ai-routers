// 职责: 读取运营方公开的站点信息（客服、备案号、公安备案、公告），官网页脚、公告条、法律页与找回密码共用。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/portal/index.tsx
// 注意事项:
//   各字段运营方没填时后端直接省略：没有就不展示，不要补默认的邮箱、域名或备案号。
import { useQuery } from '@tanstack/react-query';
import { commercialPublicApi } from './api';

export function useSiteInfo() {
  return useQuery({
    queryKey: ['commercial', 'public-site'],
    queryFn: () => commercialPublicApi.getSite(),
    staleTime: 60_000,
  });
}
