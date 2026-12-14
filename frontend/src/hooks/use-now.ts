// 职责: 提供按固定间隔刷新的当前时间戳，让倒计时类界面在渲染时读取状态而不是直接调用 Date.now()。
// 关联文件:
//   frontend/src/components/quota-badges.tsx
//   frontend/src/components/claude-reset-credits.tsx
// 注意事项:
//   首次渲染取一次时间，之后每 intervalMs 刷新；读数最多落后一个间隔，间隔要小于界面显示的时间精度。
import { useEffect, useState } from 'react';

export function useNow(intervalMs: number): number {
  const [now, setNow] = useState(() => Date.now());

  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), intervalMs);
    return () => window.clearInterval(id);
  }, [intervalMs]);

  return now;
}
