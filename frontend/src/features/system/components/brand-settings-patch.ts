// 职责: 算出品牌设置表单要提交的字段：只带改过的字段，清空的字段以空字符串提交。
// 关联文件:
//   frontend/src/features/system/components/brand-settings.tsx
//   frontend/src/features/system/data/system.ts
//   internal/server/gql/system.resolvers.go
// 注意事项:
//   后端 updateBrandSettings 把 null 或缺省当作“不修改”，只有空字符串才会清空已保存的值。
//   不要每次都带上未修改的 brandLogo：它是 base64 图片，可能很大。
//   本文件不能使用 @/ 别名导入，node --test 直接加载它。

export interface BrandDraft {
  brandName: string;
  title: string;
  brandLogo: string;
}

export interface BrandPatch {
  brandName?: string;
  title?: string;
  brandLogo?: string;
}

export function brandSettingsPatch(saved: Partial<BrandDraft> | undefined, draft: BrandDraft): BrandPatch {
  const patch: BrandPatch = {};
  if (draft.brandName !== (saved?.brandName ?? '')) patch.brandName = draft.brandName.trim();
  if (draft.title !== (saved?.title ?? '')) patch.title = draft.title.trim();
  if (draft.brandLogo !== (saved?.brandLogo ?? '')) patch.brandLogo = draft.brandLogo;
  return patch;
}
