// 职责: 「接入文档」链接：运营方填了文档地址就在新标签页打开它，没填就跳到官网首页的接入说明段落。
// 关联文件:
//   frontend/src/config/brand.ts
//   frontend/src/components/layout/app-header.tsx
//   frontend/src/features/commercial/billing/index.tsx
//   internal/commercial/service_public.go
// 注意事项:
//   要能放进 <Button asChild>：Slot 传进来的 className、ref 等属性必须原样落到 <a> 上。
import type { AnchorHTMLAttributes, Ref } from 'react';
import { Link } from '@tanstack/react-router';
import { usePublicBrand } from '@/config/brand';

type DocsLinkProps = AnchorHTMLAttributes<HTMLAnchorElement> & { ref?: Ref<HTMLAnchorElement> };

export function DocsLink(props: DocsLinkProps) {
  const { docsUrl } = usePublicBrand();
  if (docsUrl) return <a {...props} href={docsUrl} target='_blank' rel='noopener noreferrer' />;
  return <Link {...props} to='/portal' hash='docs' />;
}
