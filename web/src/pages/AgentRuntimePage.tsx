import { ArrowDownOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Alert, Card, Empty, Space, Spin, Tag, Typography } from 'antd';
import type { KeyboardEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { TicketStatusTag } from '../components/TicketBadges';
import type { AgentRuntimeKind, AgentRuntimeNode, AgentRuntimeSnapshot, AgentRuntimeStatus } from '../types/domain';

const statusTone: Record<AgentRuntimeStatus, { label: string; color: string; bg: string; border: string }> = {
  running: { label: '运行中', color: '#0958d9', bg: '#eff6ff', border: '#93c5fd' },
  queued: { label: '排队', color: '#1d4ed8', bg: '#eef2ff', border: '#a5b4fc' },
  waiting_human: { label: '待技术协助', color: '#6d28d9', bg: '#f5f3ff', border: '#c4b5fd' },
  waiting_info: { label: '待补充', color: '#b45309', bg: '#fffbeb', border: '#fcd34d' },
  idle: { label: '空闲', color: '#475569', bg: '#ffffff', border: '#e2e8f0' },
  silenced: { label: '人工处理', color: '#be123c', bg: '#fff1f2', border: '#fda4af' },
  failed: { label: '失败', color: '#be123c', bg: '#fef2f2', border: '#fca5a5' },
  offline: { label: '未接线', color: '#64748b', bg: '#f8fafc', border: '#e2e8f0' },
  standby: { label: '待命', color: '#475569', bg: '#f8fafc', border: '#e2e8f0' },
  active: { label: '已接入', color: '#15803d', bg: '#f0fdf4', border: '#86efac' },
};

const kindLabel: Record<AgentRuntimeKind, string> = {
  dingtalk: 'IM 渠道',
  web: '建单入口',
  dispatcher: '调度',
  ticket: '工单',
  curator: '知识整理',
  memory_reflect: '记忆反思',
  kb_migrator: '知识库迁移',
};

function formatTokens(value: number) {
  return value.toLocaleString('zh-CN');
}

function formatStart(value?: string) {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
}

function FlowConnector({ label }: { label: string }) {
  return (
    <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 4, margin: '4px 0' }}>
      <div style={{ width: 1.5, height: 10, background: '#cbd5e1' }} />
      <span className="mendora-flow-pill">
        <ArrowDownOutlined style={{ fontSize: 10 }} />
        {label}
      </span>
      <div style={{ width: 1.5, height: 10, background: '#cbd5e1' }} />
    </div>
  );
}

function RuntimeCard({ node, onOpen }: { node: AgentRuntimeNode; onOpen?: (ticketId: string) => void }) {
  const tone = statusTone[node.status] ?? statusTone.idle;
  const ticketId = node.ticket_id;
  const open = Boolean(ticketId && onOpen);
  const started = formatStart(node.started_at);
  const activate = () => {
    if (ticketId && onOpen) onOpen(ticketId);
  };
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === 'Enter') activate();
  };
  return (
    <div
      role={open ? 'button' : undefined}
      tabIndex={open ? 0 : undefined}
      onClick={open ? activate : undefined}
      onKeyDown={open ? onKeyDown : undefined}
      className={open ? 'mendora-card-hover' : undefined}
      style={{
        background: tone.bg,
        border: `1px solid ${tone.border}`,
        borderRadius: 10,
        padding: '12px 14px',
        minHeight: 94,
        cursor: open ? 'pointer' : 'default',
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'space-between',
      }}
    >
      <div>
        <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, alignItems: 'center' }}>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {kindLabel[node.kind]}
          </Typography.Text>
          <span style={{ color: tone.color, fontSize: 12, fontWeight: 600 }}>{tone.label}</span>
        </div>
        <Typography.Text strong ellipsis={{ tooltip: node.title }} style={{ display: 'block', marginTop: 4 }}>
          {node.ticket_number ? `${node.ticket_number}  ${node.title}` : node.title}
        </Typography.Text>
      </div>
      <div>
        {node.ticket_status ? (
          <Space size={4} wrap style={{ marginTop: 8 }}>
            <TicketStatusTag status={node.ticket_status} />
            {node.priority ? <Tag style={{ marginInlineEnd: 0 }}>{node.priority}</Tag> : null}
          </Space>
        ) : null}
        {node.detail ? (
          <div style={{ color: 'var(--mendora-muted)', fontSize: 12, lineHeight: 1.5, marginTop: 6 }}>{node.detail}</div>
        ) : null}
        {node.kind === 'ticket' && (node.tokens_in || node.tokens_out || node.calls) ? (
          <div style={{ color: 'var(--mendora-muted)', fontSize: 12, marginTop: 6 }}>
            消耗 输入 {formatTokens(node.tokens_in ?? 0)} / 输出 {formatTokens(node.tokens_out ?? 0)}
            {node.calls ? ` · ${formatTokens(node.calls)} 次` : ''}
          </div>
        ) : null}
        {started ? (
          <div style={{ color: 'var(--mendora-muted)', fontSize: 12, marginTop: 4 }}>开始于 {started}</div>
        ) : null}
      </div>
    </div>
  );
}

function AgentGrid({
  title,
  nodes,
  empty,
  onOpen,
}: {
  title: string;
  nodes: AgentRuntimeNode[];
  empty?: string;
  onOpen: (ticketId: string) => void;
}) {
  return (
    <div
      style={{
        background: 'var(--mendora-surface-subtle)',
        border: '1px solid var(--mendora-border)',
        borderRadius: 12,
        padding: 14,
      }}
    >
      <Typography.Text type="secondary" style={{ fontSize: 12, fontWeight: 600 }}>
        {title}
      </Typography.Text>
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(240px, 1fr))', gap: 12, marginTop: 10 }}>
        {nodes.length === 0 && empty ? (
          <div
            style={{
              border: '1px dashed #cbd5e1',
              borderRadius: 10,
              padding: 16,
              color: 'var(--mendora-muted)',
              background: '#fff',
              fontSize: 13,
            }}
          >
            {empty}
          </div>
        ) : (
          nodes.map((node) => <RuntimeCard key={node.id} node={node} onOpen={onOpen} />)
        )}
      </div>
    </div>
  );
}

function ProjectTopology({
  project,
  onOpen,
}: {
  project: AgentRuntimeSnapshot['projects'][number];
  onOpen: (ticketId: string) => void;
}) {
  const tickets = project.agents.filter((node) => node.kind === 'ticket');
  const others = project.agents.filter((node) => node.kind !== 'ticket');
  return (
    <Card
      title={
        <Space wrap size={8}>
          <span>{project.project_name}</span>
          <Tag color="geekblue">{project.project_key}</Tag>
          {project.project_status && project.project_status !== 'active' ? <Tag>已归档</Tag> : null}
        </Space>
      }
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        <div
          style={{
            display: 'flex',
            justifyContent: 'center',
            flexWrap: 'wrap',
            gap: 14,
          }}
        >
          {project.channels.map((node) => (
            <div key={node.id} style={{ flex: '1 1 240px', maxWidth: 320 }}>
              <RuntimeCard node={node} />
            </div>
          ))}
        </div>

        <FlowConnector label="归属与调度" />

        <div style={{ display: 'flex', justifyContent: 'center' }}>
          <div style={{ width: '100%', maxWidth: 360 }}>
            <RuntimeCard node={project.dispatcher} />
          </div>
        </div>

        <FlowConnector label="异步排查与沉淀" />

        <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          <AgentGrid title="工单处理 Agent" nodes={tickets} empty="当前没有活跃的工单 Agent" onOpen={onOpen} />
          <AgentGrid title="后台任务 Agent" nodes={others} onOpen={onOpen} />
        </div>
      </div>
    </Card>
  );
}

export function AgentRuntimePage() {
  const navigate = useNavigate();
  const { data, isLoading, isError, error, dataUpdatedAt } = useQuery({
    queryKey: ['agent-runtime'],
    queryFn: api.agentRuntime,
  });

  if (isLoading) {
    return (
      <div style={{ display: 'grid', placeItems: 'center', minHeight: 240 }}>
        <Spin />
      </div>
    );
  }
  if (isError || !data) {
    return <Alert type="error" showIcon message={error instanceof Error ? error.message : '无法读取运行状态'} />;
  }

  const summary = data.summary;
  const refreshed = dataUpdatedAt
    ? new Date(dataUpdatedAt).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' })
    : '';
  const stats = [
    { label: '运行中', value: summary.running, color: '#2563eb' },
    { label: '排队', value: summary.queued, color: '#4f46e5' },
    { label: '待技术协助', value: summary.waiting_human, color: '#7c3aed' },
    { label: '待补充', value: summary.waiting_info, color: '#d97706' },
    { label: '失败', value: summary.failed, color: '#dc2626' },
  ];

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', gap: 12, alignItems: 'flex-end', flexWrap: 'wrap' }}>
        <div>
          <Typography.Title level={4} style={{ margin: 0 }}>
            运行状态
          </Typography.Title>
          <Typography.Text type="secondary" style={{ fontSize: 13 }}>
            查看各项目多通道接入、调度分发、工单排查与后台任务实时状态
          </Typography.Text>
        </div>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          实时更新{refreshed ? ` · ${refreshed}` : ''}
        </Typography.Text>
      </div>

      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(140px, 1fr))', gap: 12 }}>
        {stats.map((item) => (
          <Card
            key={item.label}
            size="small"
            className="mendora-kpi-accent"
            style={{ ['--kpi-accent' as string]: item.color }}
          >
            <div style={{ fontSize: 12, color: 'var(--mendora-muted)' }}>{item.label}</div>
            <div style={{ fontSize: 24, fontWeight: 700, color: item.color, marginTop: 4, fontVariantNumeric: 'tabular-nums' }}>
              {item.value}
            </div>
          </Card>
        ))}
      </div>

      {data.projects.length === 0 ? (
        <Card>
          <Empty description="还没有项目" />
        </Card>
      ) : (
        data.projects.map((project) => (
          <ProjectTopology key={project.project_id} project={project} onOpen={(ticketId) => navigate(`/tickets/${ticketId}`)} />
        ))
      )}
    </Space>
  );
}
