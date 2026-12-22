// 职责: 从修改密码接口的 TOO_MANY_ATTEMPTS 错误里读出还要等多久，换算成分钟给界面提示。
// 关联文件:
//   frontend/src/features/settings/security/security-form.tsx
//   internal/server/gql/me.resolvers.go
//   internal/server/biz/auth.go
// 注意事项:
//   等待时长来自错误消息末尾 Go 的 time.Duration 文本（如 "retry in 14m59s"），后端没有单独字段。
//   本文件不能使用 @/ 别名导入，node --test 直接加载它。

export const TOO_MANY_ATTEMPTS = 'TOO_MANY_ATTEMPTS';

// Whole minutes to wait, rounded up; null when the message carries no duration.
export function passwordRetryMinutes(message: string | undefined): number | null {
  const match = /retry in ((?:\d+h)?(?:\d+m)?(?:\d+(?:\.\d+)?s)?)/.exec(message ?? '');
  if (!match || !match[1]) {
    return null;
  }
  const part = (unit: string) => Number(new RegExp(`([\\d.]+)${unit}`).exec(match[1])?.[1] ?? 0);
  const seconds = part('h') * 3600 + part('m') * 60 + part('s');
  return seconds > 0 ? Math.ceil(seconds / 60) : null;
}
