import { useQuery } from '@tanstack/react-query';
import { Alert, Card, Col, Empty, Row, Space, Spin, Statistic, Tag, Typography } from 'antd';
import type { KeyboardEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { TicketStatusTag } from '../components/TicketBadges';
import type { AgentRuntimeKind, AgentRuntimeNode, AgentRuntimeSnapshot, AgentRuntimeStatus } from '../types/domain';

const statusTone: Record<AgentRuntimeStatus, { label: string; color: string; bg: string; border: string }> = {
  running: { label: '运行中', color: '#0958d9', bg: '#e6f4ff', border: '#91caff' },
  queued: { label: '排队', color: '#1d39c4', bg: '#f0f5ff', border: '#adc6ff' },
  waiting_human: { label: '待技术协助', color: '#531dab', bg: '#f9f0ff', border: '#d3adf7' },
  waiting_info: { label: '待补充', color: '#ad6800', bg: '#fffbe6', border: '#ffe58f' },
  idle: { label: '空闲', color: '#595959', bg: '#fafafa', border: '#d9d9d9' },
  silenced: { label: '已静默', color: '#a8071a', bg: '#fff1f0', border: '#ffa39e' },
  failed: { label: '失败', color: '#a8071a', bg: '#fff2f0', border: '#ffccc7' },
  offline: { label: '未接线', color: '#8c8c8c', bg: '#fafafa', border: '#d9d9d9' },
  standby: { label: '待命', color: '#595959', bg: '#fafafa', border: '#d9d9d9' },
  active: { label: '已接入', color: '#237804', bg: '#f6ffed', border: '#b7eb8f' },
};

const kindLabel: Record<AgentRuntimeKind, string> = {
  dingtalk: 'IM 渠道',
  web: '建单入口',
  dispatcher: '调度',
  ticket: '工单 Agent',
  curator: '知识整理',
  memory_reflect: '记忆反思',
  kb_migrator: '知识库迁移',
};

const linkColor = '#c5d0dc';

function formatStart(value?: string) {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
}

function FlowStem() {
  return (
    <div aria-hidden style={{ display: 'flex', justifyContent: 'center' }}>
      <div style={{ width: 2, height: 28, background: linkColor }} />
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
      style={{
        background: tone.bg,
        border: `1px solid ${tone.border}`,
        borderRadius: 10,
        padding: '10px 12px',
        minHeight: 96,
        cursor: open ? 'pointer' : 'default',
      }}
    >
      <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, alignItems: 'center' }}>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {kindLabel[node.kind]}
        </Typography.Text>
        <span style={{ color: tone.color, fontSize: 12, fontWeight: 600 }}>{tone.label}</span>
      </div>
      <Typography.Text strong ellipsis={{ tooltip: node.title }} style={{ display: 'block', marginTop: 4 }}>
        {node.ticket_number ? `${node.ticket_number}  ${node.title}` : node.title}
      </Typography.Text>
      {node.ticket_status ? (
        <Space size={4} wrap style={{ marginTop: 6 }}>
          <TicketStatusTag status={node.ticket_status} />
          {node.priority ? <Tag>{node.priority}</Tag> : null}
        </Space>
      ) : null}
      {node.detail ? (
        <div style={{ color: '#8c8c8c', fontSize: 12, lineHeight: 1.5, marginTop: 6 }}>{node.detail}</div>
      ) : null}
      {started ? (
        <div style={{ color: '#8c8c8c', fontSize: 12, marginTop: 2 }}>开始于 {started}</div>
      ) : null}
    </div>
  );
}

function InletRow({ nodes }: { nodes: AgentRuntimeNode[] }) {
  return (
    <div style={{ display: 'flex', justifyContent: 'center' }}>
      <div style={{ display: 'flex', justifyContent: 'center', gap: 32, borderBottom: `2px solid ${linkColor}` }}>
        {nodes.map((node) => (
          <div key={node.id} style={{ width: 240, position: 'relative', paddingBottom: 16 }}>
            <RuntimeCard node={node} />
            <div
              style={{
                position: 'absolute',
                left: '50%',
                bottom: 0,
                width: 2,
                height: 16,
                background: linkColor,
                transform: 'translateX(-1px)',
              }}
            />
          </div>
        ))}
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
    <div>
      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
        {title}
      </Typography.Text>
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(230px, 1fr))', gap: 12, marginTop: 8 }}>
        {nodes.length === 0 && empty ? (
          <div style={{ border: '1px dashed #d9d9d9', borderRadius: 10, padding: 16, color: '#8c8c8c', background: '#fff' }}>{empty}</div>
        ) : (
          nodes.map((node) => <RuntimeCard key={node.id} node={node} onOpen={onOpen} />)
        )}
      </div>
    </div>
  );
}

function ProjectTopology({ project, onOpen }: { project: AgentRuntimeSnapshot['projects'][number]; onOpen: (ticketId: string) => void }) {
  const tickets = project.agents.filter((node) => node.kind === 'ticket');
  const others = project.agents.filter((node) => node.kind !== 'ticket');
  return (
    <Card
      title={
        <Space>
          <span>{project.project_name}</span>
          <Tag>{project.project_key}</Tag>
          {project.project_status && project.project_status !== 'active' ? <Tag>已归档</Tag> : null}
        </Space>
      }
    >
      <InletRow nodes={project.channels} />
      <FlowStem />
      <div style={{ display: 'flex', justifyContent: 'center' }}>
        <div style={{ width: 260 }}>
          <RuntimeCard node={project.dispatcher} />
        </div>
      </div>
      <FlowStem />
      <div style={{ borderTop: `2px solid ${linkColor}`, paddingTop: 16, display: 'flex', flexDirection: 'column', gap: 16 }}>
        <AgentGrid title="工单 Agent" nodes={tickets} empty="没有未关闭的工单" onOpen={onOpen} />
        <AgentGrid title="其他执行 Agent" nodes={others} onOpen={onOpen} />
      </div>
    </Card>
  );
}

export function AgentRuntimePage() {
  const navigate = useNavigate();
  const { data, isLoading, isError, error, dataUpdatedAt } = useQuery({
    queryKey: ['agent-runtime'],
    queryFn: api.agentRuntime,
    refetchInterval: 4000,
  });

  if (isLoading) {
    return (
      <div style={{ display: 'grid', placeItems: 'center', minHeight: 240 }}>
        <Spin />
      </div>
    );
  }
  if (isError || !data) {
    return <Alert type="error" showIcon message={error instanceof Error ? error.message : '无法读取 Agent 运行状态'} />;
  }

  const summary = data.summary;
  const refreshed = dataUpdatedAt
    ? new Date(dataUpdatedAt).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' })
    : '';
  const stats = [
    { label: '运行中', value: summary.running, color: '#1677ff' },
    { label: '排队', value: summary.queued, color: '#2f54eb' },
    { label: '待技术协助', value: summary.waiting_human, color: '#722ed1' },
    { label: '待补充', value: summary.waiting_info, color: '#d48806' },
    { label: '已静默', value: summary.silenced, color: '#cf1322' },
    { label: '失败', value: summary.failed, color: '#cf1322' },
  ];

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', gap: 16, alignItems: 'flex-end', flexWrap: 'wrap' }}>
        <div>
          <Typography.Title level={4} style={{ margin: 0 }}>
            Agent 运行
          </Typography.Title>
          <Typography.Text type="secondary">
            每个项目从 IM 渠道进入调度 Agent，再分到工单 Agent 和其他执行 Agent。工单卡片对应当前未关闭工单。
          </Typography.Text>
        </div>
        <Typography.Text type="secondary">每 4 秒刷新{refreshed ? ` · ${refreshed}` : ''}</Typography.Text>
      </div>

      <Row gutter={[12, 12]}>
        {stats.map((item) => (
          <Col key={item.label} xs={12} sm={8} md={4}>
            <Card size="small">
              <Statistic title={item.label} value={item.value} valueStyle={{ color: item.color }} />
            </Card>
          </Col>
        ))}
      </Row>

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
