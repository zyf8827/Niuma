import { Tag } from 'antd';
import type { HandlingMode, IssueKind, TicketStatus } from '../types/domain';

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

export function TicketStatusTag({ status }: { status: TicketStatus }) {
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
