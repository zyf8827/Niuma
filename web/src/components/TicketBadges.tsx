import { Tag, Tooltip } from 'antd';
import type { HandlingMode, IssueKind, TicketSource, TicketStatus } from '../types/domain';

export const priorityLevels = [
  { value: 'P1', name: '紧急', rule: '生产不可用，或错误正在扩散', color: 'red' },
  { value: 'P2', name: '高', rule: '核心功能受损，但有临时绕过办法', color: 'orange' },
  { value: 'P3', name: '中', rule: '个别功能异常，主流程还能用', color: 'blue' },
  { value: 'P4', name: '低', rule: '体验、咨询或可排期的改进', color: 'default' },
] as const;

const priorityAliases: Record<string, (typeof priorityLevels)[number]['value']> = {
  urgent: 'P1',
  critical: 'P1',
  highest: 'P1',
  sev1: 'P1',
  紧急: 'P1',
  high: 'P2',
  sev2: 'P2',
  高: 'P2',
  medium: 'P3',
  normal: 'P3',
  mid: 'P3',
  moderate: 'P3',
  sev3: 'P3',
  中: 'P3',
  low: 'P4',
  minor: 'P4',
  sev4: 'P4',
  低: 'P4',
};

export function normalizePriority(raw?: string) {
  const text = (raw ?? '').trim();
  if (!text) return 'P3';
  const upper = text.toUpperCase();
  if (upper === 'P1' || upper === 'P2' || upper === 'P3' || upper === 'P4') return upper;
  return priorityAliases[text.toLowerCase()] ?? priorityAliases[text] ?? 'P3';
}

export function priorityLevel(raw?: string) {
  const code = normalizePriority(raw);
  return priorityLevels.find((item) => item.value === code) ?? priorityLevels[2];
}

export function priorityText(raw?: string) {
  const level = priorityLevel(raw);
  return `${level.value} ${level.name}`;
}

export function PriorityTag({ priority }: { priority?: string }) {
  const level = priorityLevel(priority);
  return (
    <Tooltip title={`${level.name}：${level.rule}`}>
      <Tag color={level.color} style={{ marginInlineEnd: 0 }}>
        {level.value}
      </Tag>
    </Tooltip>
  );
}

const statusMeta: Record<TicketStatus, { label: string; color: string }> = {
  investigating: { label: '排查中', color: 'processing' },
  waiting_info: { label: '待补充', color: 'gold' },
  waiting_tech_assist: { label: '待技术协助', color: 'purple' },
  confirmed_issue: { label: '已确认缺陷', color: 'volcano' },
  answered: { label: '已答复', color: 'cyan' },
  escalated: { label: '待人工认领', color: 'red' },
  human_handling: { label: '人工处理中', color: 'magenta' },
  closed: { label: '已关闭', color: 'default' },
};

export function TicketStatusTag({ status, resolution }: { status: TicketStatus; resolution?: string }) {
  if (status === 'closed' && (resolution === 'resolved' || resolution === 'reporter_confirmed' || resolution === 'fixed')) {
    return <Tag color="green">{resolution === 'fixed' ? '已修复' : '已解决'}</Tag>;
  }
  const m = statusMeta[status] ?? { label: status, color: 'default' };
  return <Tag color={m.color}>{m.label}</Tag>;
}

export function HandlingModeTag({ mode }: { mode: HandlingMode }) {
  return mode === 'human' ? (
    <Tag color="red">人工处理</Tag>
  ) : (
    <Tag color="blue">AI 处理</Tag>
  );
}

export function IssueKindTag({ kind }: { kind: IssueKind }) {
  if (kind === 'bug') return <Tag color="error">BUG</Tag>;
  if (kind === 'enhancement') return <Tag color="orange">待优化</Tag>;
  return null;
}

export function ticketSourceLabel(source?: TicketSource): string {
  if (!source) return '来源未知';
  const platforms: Record<string, string> = { web: 'Web', dingtalk: '钉钉', feishu: '飞书', wecom: '企业微信' };
  const conversation = source.conversation_type === 'direct' ? '单聊' : source.conversation_type === 'group' ? '群聊' : '';
  return [platforms[source.platform] ?? 'IM', conversation, source.conversation_name, source.bot_name].filter(Boolean).join(' · ');
}

export function TicketSourceTag({ source }: { source?: TicketSource }) {
  return <Tag color={source?.conversation_type === 'direct' ? 'purple' : source?.conversation_type === 'group' ? 'blue' : undefined}>{ticketSourceLabel(source)}</Tag>;
}
