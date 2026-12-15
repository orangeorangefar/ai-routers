// 职责: 把文本渲染成可扫描的 QR 码 SVG（白底黑码、四格静区），内容超出容量时退回显示原文。
// 关联文件:
//   frontend/src/lib/qrcode.ts
//   frontend/scripts/verify-qrcode/verify.mjs
// 注意事项:
//   深色主题下也保持白底黑码：反色码很多扫码器识别不了。
//   SVG 结构改动后要同步 verify.mjs 里的渲染模板并重跑验证。
import { useMemo } from 'react';
import { cn } from '@/lib/utils';
import { encodeQr, QR_QUIET_ZONE, qrPathData } from '@/lib/qrcode';

interface QrCodeProps {
  value: string;
  /** Accessible name, e.g. "Alipay payment QR code". */
  label: string;
  className?: string;
}

export function QrCode({ value, label, className }: QrCodeProps) {
  const qr = useMemo(() => {
    try {
      return encodeQr(value);
    } catch {
      return null;
    }
  }, [value]);

  if (!qr) {
    return <p className='font-mono text-xs break-all'>{value}</p>;
  }
  const dim = qr.size + QR_QUIET_ZONE * 2;
  return (
    <svg
      role='img'
      aria-label={label}
      viewBox={`0 0 ${dim} ${dim}`}
      shapeRendering='crispEdges'
      className={cn('block aspect-square w-48 rounded-md', className)}
    >
      <rect width={dim} height={dim} fill='#fff' />
      <path d={qrPathData(qr)} fill='#000' />
    </svg>
  );
}
