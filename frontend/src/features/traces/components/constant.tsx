import { Circle, MessageSquare, Sparkles, Wrench, CheckCircle2, Image, Settings, Video, AudioLines, type LucideIcon } from 'lucide-react';

/**
 * span 类型到图标组件的映射
 * Icon component for each span type
 */
const SPAN_TYPE_ICONS: Readonly<Record<string, LucideIcon>> = {
  user_query: MessageSquare,
  text: MessageSquare,
  message: MessageSquare,
  thinking: Sparkles,
  llm: Sparkles,
  compaction: Sparkles,
  compaction_summary: Sparkles,
  tool_use: Wrench,
  function_call: Wrench,
  tool_result: CheckCircle2,
  function_result: CheckCircle2,
  user_image_url: Image,
  image_url: Image,
  user_video_url: Video,
  video_url: Video,
  user_input_audio: AudioLines,
  audio: AudioLines,
  system_instruction: Settings,
};

/**
 * 根据 span 类型渲染对应的图标
 * Renders the icon for a span type. The icon comes from a static table rather
 * than a function call, so callers do not create a component while rendering.
 */
export function SpanTypeIcon({ spanType, className }: { spanType: string; className?: string }) {
  const normalizedType = spanType?.toLowerCase() || '';
  const Icon = Object.hasOwn(SPAN_TYPE_ICONS, normalizedType) ? SPAN_TYPE_ICONS[normalizedType] : Circle;

  return <Icon className={className} />;
}
