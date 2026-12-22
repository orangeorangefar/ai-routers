// 职责: 判断列表查询是否该显示加载失败：手里没有可显示的数据，并且已经有请求失败过。
// 关联文件:
//   frontend/src/components/table-load-error.tsx
//   frontend/src/features/requests/index.tsx
//   frontend/src/features/traces/index.tsx
//   frontend/src/features/threads/index.tsx
// 注意事项:
//   TanStack Query 在没有数据时重新请求，会把 status 重置为 pending、failureCount 清零，只有 errorUpdateCount 保留；
//   只看 isError 或 failureCount，重试和自动刷新时会在失败提示和骨架屏之间来回闪。
//   本文件不能使用 @/ 别名导入，node --test 直接加载它。

export interface QueryLoadState {
  data: unknown;
  failureCount: number;
  errorUpdateCount: number;
}

// From the first failed attempt, not only once every retry has failed: the failure toast shows right away, and the
// table should stop showing skeletons with it. Data from an earlier load stays on screen when a refresh fails.
export function queryLoadFailed({ data, failureCount, errorUpdateCount }: QueryLoadState): boolean {
  return data === undefined && (failureCount > 0 || errorUpdateCount > 0);
}
