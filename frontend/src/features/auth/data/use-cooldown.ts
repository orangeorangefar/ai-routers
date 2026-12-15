// 职责: 记录一个截止时间并按秒给出剩余时间，用于验证码重发冷却和 429 等待倒计时。
// 关联文件:
//   frontend/src/hooks/use-now.ts
//   frontend/src/features/auth/sign-in/components/user-auth-form.tsx
import { useState } from 'react';
import { useNow } from '@/hooks/use-now';

export function useCooldown() {
  const [until, setUntil] = useState(0);
  const now = useNow(1000);
  return {
    /** Whole seconds left, 0 when not cooling down. */
    remaining: Math.max(0, Math.ceil((until - now) / 1000)),
    /** Starts a cooldown; call from event handlers only. */
    start: (seconds: number) => setUntil(Date.now() + seconds * 1000),
  };
}
