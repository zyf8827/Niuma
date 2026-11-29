import {
  ArrowDownOutlined,
  BookOutlined,
  BranchesOutlined,
  ClockCircleOutlined,
  DatabaseOutlined,
  ExclamationCircleOutlined,
  ExperimentOutlined,
  GlobalOutlined,
  LoadingOutlined,
  RobotOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Alert, Card, Empty, Space, Spin, Tooltip, Typography } from 'antd';
import type { KeyboardEvent, ReactNode } from 'react';
import { useEffect, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { runtimeFlows } from '../live';
import { cacheHitPercent, formatTokens } from '../format';
import { PriorityTag, TicketStatusTag } from './TicketBadges';
import type {
  AgentRuntimeFact,
  AgentRuntimeFactTone,
  AgentRuntimeKind,
  AgentRuntimeNode,
  AgentRuntimeSnapshot,
  AgentRuntimeStatus,
  RuntimeFlow,
} from '../types/domain';

const statusTone: Record<
  AgentRuntimeStatus,
  { label: string; color: string; bg: string; border: string; iconBg: string }
> = {
  running: {
    label: '运行中',
    color: '#1d4ed8',
    bg: 'linear-gradient(160deg, #eff6ff 0%, #f5f3ff 100%)',
    border: '#60a5fa',
    iconBg: '#dbeafe',
  },
  queued: {
    label: '排队中',
    color: '#4338ca',
    bg: 'linear-gradient(160deg, #eef2ff 0%, #ffffff 100%)',
    border: '#a5b4fc',
    iconBg: '#e0e7ff',
  },
  waiting_human: {
    label: '待技术协助',
    color: '#6d28d9',
    bg: 'linear-gradient(160deg, #f5f3ff 0%, #ffffff 100%)',
    border: '#c4b5fd',
    iconBg: '#ede9fe',
  },
  waiting_info: {
    label: '待补充',
    color: '#b45309',
    bg: 'linear-gradient(160deg, #fffbeb 0%, #ffffff 100%)',
    border: '#fcd34d',
    iconBg: '#fef3c7',
  },
  idle: {
    label: '空闲',
    color: '#475569',
    bg: '#ffffff',
    border: '#e2e8f0',
    iconBg: '#f1f5f9',
  },
  silenced: {
    label: '人工处理',
    color: '#be123c',
    bg: '#fff1f2',
    border: '#fda4af',
    iconBg: '#ffe4e6',
  },
  failed: {
    label: '异常',
    color: '#be123c',
    bg: 'linear-gradient(160deg, #fef2f2 0%, #ffffff 100%)',
    border: '#fca5a5',
    iconBg: '#fee2e2',
  },
  offline: {
    label: '未接线',
    color: '#64748b',
    bg: '#f8fafc',
    border: '#e2e8f0',
    iconBg: '#f1f5f9',
  },
  disabled: {
    label: '已停用',
    color: '#64748b',
    bg: '#f8fafc',
    border: '#e2e8f0',
    iconBg: '#f1f5f9',
  },
  standby: {
    label: '待命',
    color: '#475569',
    bg: '#f8fafc',
    border: '#e2e8f0',
    iconBg: '#f1f5f9',
  },
  active: {
    label: '在线',
    color: '#15803d',
    bg: 'linear-gradient(160deg, #f0fdf4 0%, #ffffff 100%)',
    border: '#86efac',
    iconBg: '#dcfce7',
  },
};

const kindMeta: Record<AgentRuntimeKind, { label: string; icon: ReactNode }> = {
  im: { label: 'IM 机器人', icon: <RobotOutlined /> },
  web: { label: '建单入口', icon: <GlobalOutlined /> },
  dispatcher: { label: '调度中枢', icon: <BranchesOutlined /> },
  qa: { label: '知识问答', icon: <BookOutlined /> },
  ticket: { label: '工单排查', icon: <ThunderboltOutlined /> },
  curator: { label: '知识整理', icon: <BookOutlined /> },
  memory_reflect: { label: '记忆反思', icon: <ExperimentOutlined /> },
  kb_migrator: { label: '知识库迁移', icon: <DatabaseOutlined /> },
};

const factToneStyle: Record<AgentRuntimeFactTone, { color: string; bg: string; border: string }> = {
  default: { color: '#334155', bg: 'rgba(255, 255, 255, 0.85)', border: 'rgba(148, 163, 184, 0.28)' },
  info: { color: '#1d4ed8', bg: 'rgba(239, 246, 255, 0.9)', border: 'rgba(147, 197, 253, 0.55)' },
  success: { color: '#15803d', bg: 'rgba(240, 253, 244, 0.9)', border: 'rgba(134, 239, 172, 0.6)' },
  warning: { color: '#b45309', bg: 'rgba(255, 251, 235, 0.95)', border: 'rgba(252, 211, 77, 0.65)' },
  danger: { color: '#be123c', bg: 'rgba(254, 242, 242, 0.95)', border: 'rgba(252, 165, 165, 0.65)' },
  accent: { color: '#6d28d9', bg: 'rgba(245, 243, 255, 0.92)', border: 'rgba(196, 181, 253, 0.6)' },
};

function formatDateTime(value?: string) {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
}

function formatRelativeFuture(value: string | undefined, nowMs: number) {
  if (!value) return '';
  const target = new Date(value).getTime();
  if (Number.isNaN(target)) return '';
  const diffSec = Math.round((target - nowMs) / 1000);
  if (diffSec <= 30) return '即将执行';
  const diffMin = Math.round(diffSec / 60);
  if (diffMin < 60) return `约 ${diffMin} 分钟后`;
  const hours = Math.floor(diffMin / 60);
  const mins = diffMin % 60;
  if (hours < 24) {
    return mins > 0 ? `约 ${hours} 小时 ${mins} 分钟后` : `约 ${hours} 小时后`;
  }
  const days = Math.floor(hours / 24);
  const remHours = hours % 24;
  return remHours > 0 ? `约 ${days} 天 ${remHours} 小时后` : `约 ${days} 天后`;
}

function StatusBeacon({ status, color }: { status: AgentRuntimeStatus; color: string }) {
  const pulseClass =
    status === 'running' || status === 'queued' || status === 'failed'
      ? 'niuma-beacon--pulse'
      : status === 'active' || status === 'waiting_human' || status === 'waiting_info'
        ? 'niuma-beacon--slow'
        : '';
  return (
    <span className={`niuma-beacon ${pulseClass}`} style={{ color }}>
      <span className="niuma-beacon-dot" />
    </span>
  );
}

function FlowConnector({ label }: { label: string }) {
  return (
    <div className="niuma-flow-connector">
      <div className="niuma-flow-track" aria-hidden="true" />
      <span className="niuma-flow-pill">
        <ArrowDownOutlined style={{ fontSize: 10 }} />
        {label}
      </span>
    </div>
  );
}

function playRuntimeFlow(canvas: HTMLDivElement, from: HTMLElement, to: HTMLElement) {
  const canvasRect = canvas.getBoundingClientRect();
  const source = from.getBoundingClientRect();
  const target = to.getBoundingClientRect();
  const dx = target.left + target.width / 2 - (source.left + source.width / 2);
  const dy = target.top + target.height / 2 - (source.top + source.height / 2);
  const edge = (rect: DOMRect, direction: number) => {
    const scale = Math.min(rect.width / (2 * Math.abs(dx)), rect.height / (2 * Math.abs(dy)));
    return {
      x: rect.left + rect.width / 2 + direction * dx * scale - canvasRect.left - canvas.clientLeft,
      y: rect.top + rect.height / 2 + direction * dy * scale - canvasRect.top - canvas.clientTop,
    };
  };
  const distance = Math.hypot(dx, dy);
  if (distance === 0) return;
  const start = edge(source, 1);
  const end = edge(target, -1);
  const travel = Math.hypot(end.x - start.x, end.y - start.y);
  const bend = Math.min(32, travel / 4);
  const particle = document.createElement('span');
  particle.className = 'niuma-flow-particle';
  particle.setAttribute('aria-hidden', 'true');
  canvas.append(particle);
  const frames = [0, 0.15, 0.35, 0.5, 0.65, 0.85, 1].map((offset) => {
    const arc = Math.sin(offset * Math.PI) * bend;
    const x = start.x + (end.x - start.x) * offset - dy / distance * arc;
    const y = start.y + (end.y - start.y) * offset + dx / distance * arc;
    return { offset, transform: `translate(${x}px, ${y}px)`, opacity: offset === 0 || offset === 1 ? 0 : 1 };
  });
  const animation = particle.animate(frames, { duration: Math.min(1500, 650 + travel), easing: 'ease-in-out' });
  animation.onfinish = () => particle.remove();
}

function FactChips({ facts }: { facts?: AgentRuntimeFact[] }) {
  if (!facts || facts.length === 0) return null;
  return (
    <div className="niuma-fact-grid">
      {facts.map((fact) => {
        const style = factToneStyle[fact.tone ?? 'default'] ?? factToneStyle.default;
        return (
          <span
            key={`${fact.label}:${fact.value}`}
            className="niuma-fact-chip"
            style={{ background: style.bg, borderColor: style.border }}
          >
            <span className="niuma-fact-label">{fact.label}</span>
            <span className="niuma-fact-value" style={{ color: style.color }}>
              {fact.value}
            </span>
          </span>
        );
      })}
    </div>
  );
}

function liveActionClass(status: AgentRuntimeStatus) {
  if (status === 'running') return 'niuma-live-action niuma-live-action--running';
  if (status === 'queued') return 'niuma-live-action niuma-live-action--queued';
  if (status === 'waiting_human' || status === 'waiting_info') return 'niuma-live-action niuma-live-action--waiting';
  if (status === 'failed') return 'niuma-live-action niuma-live-action--failed';
  return 'niuma-live-action niuma-live-action--active';
}

function cardModifierClass(status: AgentRuntimeStatus) {
  if (status === 'running') return 'niuma-runtime-card--running';
  if (status === 'queued') return 'niuma-runtime-card--queued';
  if (status === 'waiting_human' || status === 'waiting_info') return 'niuma-runtime-card--waiting';
  if (status === 'failed') return 'niuma-runtime-card--failed';
  if (status === 'active') return 'niuma-runtime-card--active';
  return '';
}

function RuntimeCard({
  node,
  nowMs,
  onOpen,
}: {
  node: AgentRuntimeNode;
  nowMs: number;
  onOpen?: (ticketId: string) => void;
}) {
  const tone = statusTone[node.status] ?? statusTone.idle;
  const meta = kindMeta[node.kind] ?? { label: node.kind, icon: <RobotOutlined /> };
  const ticketId = node.ticket_id;
  const open = Boolean(ticketId && onOpen);
  const started = formatDateTime(node.started_at);
  const ended = formatDateTime(node.ended_at);
  const nextRun = formatDateTime(node.next_run_at);
  const nextRunRel = formatRelativeFuture(node.next_run_at, nowMs);

  const activate = () => {
    if (ticketId && onOpen) onOpen(ticketId);
  };
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === 'Enter') activate();
  };

  const showLiveAction = Boolean(node.current_action);
  const showDetail =
    Boolean(node.detail) &&
    !(node.kind === 'kb_migrator' && node.facts && node.facts.length > 0 && node.status !== 'failed');
  const showUsage = (node.kind === 'ticket' || node.kind === 'kb_migrator') && Boolean(node.tokens_in || node.tokens_out || node.calls);
  const cacheHit = cacheHitPercent(node.cached_tokens_in, node.tokens_in ?? 0);

  const timeLabel =
    node.kind === 'im'
      ? started
        ? `最近回调 ${started}`
        : ''
      : ended && node.status !== 'running'
        ? `最近完成 ${ended}`
        : started
          ? `开始于 ${started}`
          : '';

  return (
    <div
      data-runtime-node={node.ticket_id ?? (node.kind === 'im' ? node.id : node.kind)}
      role={open ? 'button' : undefined}
      tabIndex={open ? 0 : undefined}
      onClick={open ? activate : undefined}
      onKeyDown={open ? onKeyDown : undefined}
      className={`niuma-runtime-card ${cardModifierClass(node.status)} ${open ? 'niuma-card-hover' : ''}`}
      style={{
        background: tone.bg,
        border: `1px solid ${tone.border}`,
        minHeight: 112,
        cursor: open ? 'pointer' : 'default',
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'space-between',
      }}
    >
      <div>
        <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, alignItems: 'center' }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
            <span
              style={{
                width: 26,
                height: 26,
                borderRadius: 7,
                background: tone.iconBg,
                color: tone.color,
                display: 'inline-flex',
                alignItems: 'center',
                justifyContent: 'center',
                fontSize: 14,
                flexShrink: 0,
              }}
            >
              {node.status === 'running' ? <LoadingOutlined spin /> : meta.icon}
            </span>
            <Typography.Text type="secondary" style={{ fontSize: 12, fontWeight: 500 }}>
              {meta.label}
            </Typography.Text>
          </div>
          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 6,
              color: tone.color,
              fontSize: 12,
              fontWeight: 600,
              flexShrink: 0,
            }}
          >
            <StatusBeacon status={node.status} color={tone.color} />
            {tone.label}
          </span>
        </div>

        <Typography.Text strong ellipsis={{ tooltip: node.title }} style={{ display: 'block', marginTop: 8, fontSize: 14 }}>
          {node.ticket_number ? `${node.ticket_number}  ${node.title}` : node.title}
        </Typography.Text>

        {node.ticket_status ? (
          <Space size={4} wrap style={{ marginTop: 6 }}>
            <TicketStatusTag status={node.ticket_status} />
            {node.priority ? <PriorityTag priority={node.priority} /> : null}
          </Space>
        ) : null}

        {showLiveAction ? (
          <div className={liveActionClass(node.status)}>
            {node.status === 'running' ? (
              <LoadingOutlined spin style={{ flexShrink: 0 }} />
            ) : node.status === 'failed' ? (
              <ExclamationCircleOutlined style={{ flexShrink: 0 }} />
            ) : (
              <ThunderboltOutlined style={{ flexShrink: 0 }} />
            )}
            <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
              <Tooltip title={node.current_action}>{node.current_action}</Tooltip>
            </span>
          </div>
        ) : null}

        <FactChips facts={node.facts} />
      </div>

      <div>
        {showDetail ? (
          <div style={{ color: 'var(--niuma-muted)', fontSize: 12, lineHeight: 1.5, marginTop: 8 }}>{node.detail}</div>
        ) : null}

        {nextRun || node.schedule_hint ? (
          <div className="niuma-schedule-bar">
            <ClockCircleOutlined style={{ marginTop: 2, flexShrink: 0, color: '#6366f1' }} />
            <div style={{ minWidth: 0 }}>
              {nextRun ? (
                <div style={{ color: '#1e293b', fontWeight: 500 }}>
                  预计下次执行：{nextRun}
                  {nextRunRel ? <span style={{ color: '#4f46e5', marginLeft: 6 }}>（{nextRunRel}）</span> : null}
                </div>
              ) : null}
              {node.schedule_hint ? <div style={{ color: '#64748b' }}>{node.schedule_hint}</div> : null}
            </div>
          </div>
        ) : null}

        {showUsage || timeLabel ? (
          <div
            style={{
              display: 'flex',
              flexWrap: 'wrap',
              justifyContent: 'space-between',
              gap: '4px 12px',
              marginTop: 8,
              paddingTop: 6,
              borderTop: '1px solid rgba(148, 163, 184, 0.18)',
              color: 'var(--niuma-muted)',
              fontSize: 11.5,
            }}
          >
            {showUsage ? (
              <Tooltip
                title={
                  cacheHit
                    ? `输入 ${formatTokens(node.tokens_in ?? 0)}（缓存命中 ${formatTokens(node.cached_tokens_in ?? 0)} · ${cacheHit}） / 输出 ${formatTokens(node.tokens_out ?? 0)}${node.calls ? ` · ${formatTokens(node.calls)} 次调用` : ''}`
                    : undefined
                }
              >
                <span>
                  Token 输入 {formatTokens(node.tokens_in ?? 0)}
                  {cacheHit ? `（缓存 ${cacheHit}）` : ''}{' '}
                  / 输出 {formatTokens(node.tokens_out ?? 0)}
                  {node.calls ? ` · ${formatTokens(node.calls)} 次` : ''}
                </span>
              </Tooltip>
            ) : (
              <span />
            )}
            {timeLabel ? <span>{timeLabel}</span> : null}
          </div>
        ) : null}
      </div>
    </div>
  );
}

function AgentGrid({
  title,
  subtitle,
  nodes,
  empty,
  nowMs,
  onOpen,
}: {
  title: string;
  subtitle?: string;
  nodes: AgentRuntimeNode[];
  empty?: string;
  nowMs: number;
  onOpen: (ticketId: string) => void;
}) {
  return (
    <div
      style={{
        background: 'rgba(255, 255, 255, 0.78)',
        backdropFilter: 'blur(4px)',
        border: '1px solid var(--niuma-border)',
        borderRadius: 12,
        padding: 14,
      }}
    >
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8 }}>
        <Typography.Text style={{ fontSize: 13, fontWeight: 600, color: '#334155' }}>{title}</Typography.Text>
        {subtitle ? (
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {subtitle}
          </Typography.Text>
        ) : null}
      </div>
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(280px, 1fr))', gap: 12, marginTop: 10 }}>
        {nodes.length === 0 && empty ? (
          <div
            style={{
              border: '1px dashed #cbd5e1',
              borderRadius: 10,
              padding: 16,
              color: 'var(--niuma-muted)',
              background: '#fff',
              fontSize: 13,
            }}
          >
            {empty}
          </div>
        ) : (
          nodes.map((node) => <RuntimeCard key={node.id} node={node} nowMs={nowMs} onOpen={onOpen} />)
        )}
      </div>
    </div>
  );
}

function countStatus(project: AgentRuntimeSnapshot['projects'][number], status: AgentRuntimeStatus) {
  const nodes = [project.dispatcher, project.qa, ...project.agents];
  return nodes.filter((node) => node.status === status).length;
}

export function ProjectRuntimePanel({ projectId }: { projectId: string }) {
  const navigate = useNavigate();
  const canvasRef = useRef<HTMLDivElement>(null);
  const [nowMs, setNowMs] = useState(() => Date.now());

  useEffect(() => {
    const timer = window.setInterval(() => setNowMs(Date.now()), 30_000);
    return () => window.clearInterval(timer);
  }, []);

  const { data, isLoading, isError, error, dataUpdatedAt } = useQuery({
    queryKey: ['agent-runtime'],
    queryFn: api.agentRuntime,
    refetchInterval: (query) => {
      const snap = query.state.data;
      const prj = snap?.projects.find((item) => item.project_id === projectId);
      if (!prj) return false;
      const busy = [prj.dispatcher, ...prj.agents].some(
        (node) => node.status === 'running' || node.status === 'queued',
      );
      return busy ? 3000 : prj.channels.some((node) => node.kind === 'im') ? 10000 : false;
    },
  });

  const project = data?.projects.find((item) => item.project_id === projectId);
  const showCanvas = !!project && !isError;
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!showCanvas || !canvas) return;
    const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
    const timers = new Set<number>();
    const receive = (event: Event) => {
      const { project_id, from, to } = (event as CustomEvent<RuntimeFlow>).detail;
      if (project_id !== projectId || from === to || timers.size >= 32 || reducedMotion.matches) return;
      const deadline = performance.now() + 2000;
      const play = () => {
        if (reducedMotion.matches) return;
        const source = canvas.querySelector<HTMLElement>(`[data-runtime-node="${CSS.escape(from)}"]`);
        const target = canvas.querySelector<HTMLElement>(`[data-runtime-node="${CSS.escape(to)}"]`);
        if (source && target) {
          if (canvas.querySelectorAll('.niuma-flow-particle').length < 32) playRuntimeFlow(canvas, source, target);
        } else if (performance.now() < deadline) {
          // A committed handoff can arrive before the topology refresh adds its ticket card.
          const timer = window.setTimeout(() => {
            timers.delete(timer);
            play();
          }, 100);
          timers.add(timer);
        }
      };
      play();
    };
    runtimeFlows.addEventListener('flow', receive);
    return () => {
      runtimeFlows.removeEventListener('flow', receive);
      timers.forEach((timer) => window.clearTimeout(timer));
      canvas.querySelectorAll('.niuma-flow-particle').forEach((particle) => particle.remove());
    };
  }, [projectId, showCanvas]);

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

  if (!project) {
    return <Empty description="当前项目还没有运行数据" />;
  }

  const refreshed = dataUpdatedAt
    ? new Date(dataUpdatedAt).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' })
    : '';
  const runningCount = countStatus(project, 'running');
  const queuedCount = countStatus(project, 'queued');
  const waitingHumanCount = countStatus(project, 'waiting_human');
  const waitingInfoCount = countStatus(project, 'waiting_info');
  const failedCount = countStatus(project, 'failed') + project.channels.filter((node) => node.status === 'failed').length;

  const stats = [
    { label: '运行中', value: runningCount, color: '#2563eb', pulse: runningCount > 0 },
    { label: '排队', value: queuedCount, color: '#4f46e5', pulse: queuedCount > 0 },
    { label: '待技术协助', value: waitingHumanCount, color: '#7c3aed', pulse: false },
    { label: '待补充', value: waitingInfoCount, color: '#d97706', pulse: false },
    { label: '异常 / 失败', value: failedCount, color: '#dc2626', pulse: failedCount > 0 },
  ];

  const tickets = project.agents.filter((node) => node.kind === 'ticket');
  const others = project.agents.filter((node) => node.kind !== 'ticket');
  const openTicket = (ticketId: string) => navigate(`/tickets/${ticketId}`);

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 8 }}>
        <div style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
          <StatusBeacon
            status={runningCount > 0 ? 'running' : 'active'}
            color={runningCount > 0 ? '#2563eb' : '#16a34a'}
          />
          <Typography.Text style={{ fontSize: 13, fontWeight: 500, color: '#1e293b' }}>
            {runningCount > 0
              ? `当前有 ${runningCount} 个 Agent 正在工作`
              : queuedCount > 0
                ? `当前有 ${queuedCount} 个任务排队中`
                : '系统在线待命，等待事件触发'}
          </Typography.Text>
        </div>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          实时连接{refreshed ? ` · 最近刷新 ${refreshed}` : ''}
        </Typography.Text>
      </div>

      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(140px, 1fr))', gap: 12 }}>
        {stats.map((item) => (
          <Card
            key={item.label}
            size="small"
            className={`niuma-kpi-accent ${item.pulse ? 'niuma-kpi-live' : ''}`}
            style={{ ['--kpi-accent' as string]: item.color }}
          >
            <div style={{ fontSize: 12, color: 'var(--niuma-muted)' }}>{item.label}</div>
            <div style={{ fontSize: 24, fontWeight: 700, color: item.color, marginTop: 4, fontVariantNumeric: 'tabular-nums' }}>
              {item.value}
            </div>
          </Card>
        ))}
      </div>

      <div className="niuma-runtime-canvas" key={projectId} ref={canvasRef}>
        <div style={{ display: 'flex', flexDirection: 'column' }}>
          <div style={{ display: 'flex', justifyContent: 'center', flexWrap: 'wrap', gap: 14 }}>
            {project.channels.map((node) => (
              <div key={node.id} style={{ flex: '1 1 300px', maxWidth: 440 }}>
                <RuntimeCard node={node} nowMs={nowMs} />
              </div>
            ))}
          </div>

          <FlowConnector label="归属与调度" />

          <div style={{ display: 'flex', justifyContent: 'center' }}>
            <div style={{ width: '100%', maxWidth: 460 }}>
              <RuntimeCard node={project.dispatcher} nowMs={nowMs} />
            </div>
          </div>

          <FlowConnector label="知识问答" />
          <div style={{ width: '100%', maxWidth: 460, alignSelf: 'center' }}>
            <RuntimeCard node={project.qa} nowMs={nowMs} />
          </div>

          <FlowConnector label="工单排查与知识沉淀" />

          <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
            <AgentGrid
              title="工单处理 Agent"
              subtitle={tickets.length > 0 ? `${tickets.length} 个未关闭工单（点击卡片进入工单）` : undefined}
              nodes={tickets}
              empty="当前没有未关闭工单"
              nowMs={nowMs}
              onOpen={openTicket}
            />
            <AgentGrid
              title="后台任务 Agent"
              subtitle="知识库迁移 · 知识整理 · 记忆反思"
              nodes={others}
              nowMs={nowMs}
              onOpen={openTicket}
            />
          </div>
        </div>
      </div>
    </Space>
  );
}
