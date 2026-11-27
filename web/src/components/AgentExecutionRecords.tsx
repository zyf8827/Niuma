import {
  CheckCircleOutlined,
  CloseCircleOutlined,
  DownOutlined,
  ExpandAltOutlined,
  RightOutlined,
  ShrinkOutlined,
  StopOutlined,
  SyncOutlined,
} from '@ant-design/icons';
import { Button, Segmented, Space, Tag, Typography } from 'antd';
import { useEffect, useMemo, useState } from 'react';
import { cacheHitPercent } from '../format';
import type { AgentEvent, AgentRun } from '../types/domain';

interface AgentExecutionRecordsProps {
  runs: AgentRun[];
  selectedRunId: string;
  onSelectRun: (runId: string) => void;
  events: AgentEvent[];
  loading?: boolean;
}

const roleLabelMap: Record<string, string> = {
  ticket: '工单 Agent',
  dispatcher: '调度 Agent',
  curator: '总结 Agent',
  memory_reflect: '记忆反思',
  kb_migrator: '知识迁移',
};

const runStatusMeta: Record<string, { label: string; color: string }> = {
  running: { label: '运行中', color: 'processing' },
  completed: { label: '已完成', color: 'success' },
  cancelled: { label: '已取消', color: 'default' },
  failed: { label: '失败', color: 'error' },
};

const stopReasonLabelMap: Record<string, string> = {
  end_turn: '正常结束',
  yield: '已让出控制权',
  budget_steps: '达到步数上限',
  budget_tokens: '达到 Token 上限',
  budget_time: '达到时长上限',
  cancelled: '已取消',
  error: '执行异常',
};

const eventTypeMeta: Record<string, { label: string; color: string }> = {
  llm_request: { label: '模型请求', color: 'default' },
  llm_response: { label: '模型响应', color: 'geekblue' },
  tool_call: { label: '工具调用', color: 'purple' },
  tool_result: { label: '工具结果', color: 'green' },
  compaction: { label: '上下文压缩', color: 'orange' },
  inbox_message: { label: '插话消息', color: 'cyan' },
  error: { label: '执行异常', color: 'red' },
};

function formatClockTime(value?: string): string {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleTimeString('zh-CN', {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  });
}

function formatDuration(startedAt?: string, endedAt?: string): string {
  if (!startedAt) return '';
  const start = new Date(startedAt).getTime();
  if (Number.isNaN(start)) return '';
  const end = endedAt ? new Date(endedAt).getTime() : Date.now();
  if (Number.isNaN(end) || end < start) return '';
  const sec = Math.round((end - start) / 1000);
  if (sec < 60) return `${sec}s`;
  const min = Math.floor(sec / 60);
  const rem = sec % 60;
  return `${min}m${rem > 0 ? ` ${rem}s` : ''}`;
}

function tryParseJson(value: unknown): unknown {
  if (typeof value !== 'string') return value;
  const trimmed = value.trim();
  if (!trimmed || (trimmed[0] !== '{' && trimmed[0] !== '[')) return value;
  try {
    return JSON.parse(trimmed);
  } catch {
    return value;
  }
}

function truncateLine(text: string, maxLen = 110): string {
  const single = text.replace(/\s+/g, ' ').trim();
  if (single.length <= maxLen) return single;
  return `${single.slice(0, maxLen)}…`;
}

function firstNonEmptyLine(text: string): string {
  for (const line of text.split(/\r?\n/)) {
    const trimmed = line.trim();
    if (trimmed) return trimmed;
  }
  return '';
}

function summarizeToolArgs(name: string, rawArgs: unknown): string {
  const parsed = tryParseJson(rawArgs);
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return typeof rawArgs === 'string' && rawArgs.trim() ? truncateLine(rawArgs, 90) : '';
  }
  const obj = parsed as Record<string, unknown>;
  const preferredKeys = ['command', 'query', 'path', 'pattern', 'ticket_id', 'title', 'summary', 'reason', 'text'];
  for (const k of preferredKeys) {
    if (typeof obj[k] === 'string' && obj[k].trim()) {
      const prefix = k === 'command' || k === 'query' || k === 'path' || k === 'pattern' ? `${k}: ` : '';
      return truncateLine(`${prefix}${obj[k]}`, 95);
    }
  }
  if (name === 'submit_conclusion' && typeof obj.confidence === 'string') {
    return `confidence=${obj.confidence}`;
  }
  const pairs = Object.entries(obj)
    .slice(0, 3)
    .map(([k, v]) => `${k}=${typeof v === 'string' ? v : JSON.stringify(v)}`);
  return truncateLine(pairs.join(', '), 95);
}

function summarizeToolOutput(rawOutput: unknown, isError: boolean): string {
  if (typeof rawOutput !== 'string') {
    return rawOutput != null ? truncateLine(JSON.stringify(rawOutput), 95) : '';
  }
  const parsed = tryParseJson(rawOutput);
  if (Array.isArray(parsed)) {
    if (parsed.length === 0) return '返回 0 条结果';
    const first = parsed[0];
    if (first && typeof first === 'object') {
      const rec = first as Record<string, unknown>;
      const hint =
        (typeof rec.title === 'string' && rec.title) ||
        (typeof rec.path === 'string' && rec.path) ||
        (typeof rec.number === 'string' && rec.number) ||
        '';
      return hint ? `返回 ${parsed.length} 条结果 · ${truncateLine(hint, 70)}` : `返回 ${parsed.length} 条结果`;
    }
    return `返回 ${parsed.length} 条结果`;
  }
  if (parsed && typeof parsed === 'object') {
    const obj = parsed as Record<string, unknown>;
    if (typeof obj.error === 'string' && obj.error) return truncateLine(obj.error, 95);
    if (typeof obj.ticket_number === 'string') return `工单 ${obj.ticket_number}`;
    if (typeof obj.path === 'string') return truncateLine(obj.path, 95);
    const keys = Object.keys(obj);
    return keys.length > 0 ? truncateLine(JSON.stringify(obj), 95) : '空对象';
  }
  const lines = rawOutput.split(/\r?\n/);
  const first = firstNonEmptyLine(rawOutput);
  if (!first) return isError ? '执行失败（无输出）' : '完成（无输出）';
  const lineSuffix = lines.length > 1 ? ` （共 ${lines.length} 行）` : '';
  return `${truncateLine(first, 85)}${lineSuffix}`;
}

function summarizeEvent(ev: AgentEvent): {
  tagLabel: string;
  tagColor: string;
  badgeText?: string;
  summary: string;
  isError?: boolean;
} {
  const p = (ev.payload && typeof ev.payload === 'object' ? ev.payload : {}) as Record<string, unknown>;
  const meta = eventTypeMeta[ev.type] ?? { label: ev.type, color: 'default' };

  switch (ev.type) {
    case 'llm_request': {
      const step = p.step != null ? `第 ${p.step} 步` : '';
      const profile = typeof p.profile === 'string' ? p.profile : '';
      const msgCount = p.message_count != null ? `${p.message_count} 条上下文` : '';
      return {
        tagLabel: meta.label,
        tagColor: meta.color,
        summary: [step, profile, msgCount].filter(Boolean).join(' · ') || '发起模型推理',
      };
    }
    case 'llm_response': {
      const model = typeof p.model === 'string' ? p.model : '';
      const toolCalls = typeof p.tool_calls === 'number' ? p.tool_calls : 0;
      const finish = typeof p.finish_reason === 'string' ? p.finish_reason : '';
      const tin = typeof p.tokens_in === 'number' ? p.tokens_in : null;
      const cachedIn = typeof p.cached_tokens_in === 'number' ? p.cached_tokens_in : 0;
      const tout = typeof p.tokens_out === 'number' ? p.tokens_out : null;
      const hit = tin != null ? cacheHitPercent(cachedIn, tin) : null;
      const cachePart = hit ? `(缓存${hit})` : '';
      const tokenPart = tin != null && tout != null ? `↑${tin.toLocaleString()}${cachePart} ↓${tout.toLocaleString()}` : '';
      const content = typeof p.content === 'string' ? p.content.trim() : '';
      const actionPart = toolCalls > 0 ? `调用 ${toolCalls} 个工具` : finish === 'stop' ? '文本答复' : finish;
      const snippet = content ? `“${truncateLine(content, 55)}”` : '';
      return {
        tagLabel: meta.label,
        tagColor: meta.color,
        badgeText: model || undefined,
        summary: [actionPart, tokenPart, snippet].filter(Boolean).join(' · ') || '模型响应完成',
      };
    }
    case 'tool_call': {
      const name = typeof p.name === 'string' ? p.name : 'tool';
      return {
        tagLabel: meta.label,
        tagColor: meta.color,
        badgeText: name,
        summary: summarizeToolArgs(name, p.arguments) || '无参数',
      };
    }
    case 'tool_result': {
      const name = typeof p.name === 'string' ? p.name : 'tool';
      const isErr = p.is_error === true;
      return {
        tagLabel: isErr ? '工具报错' : meta.label,
        tagColor: isErr ? 'red' : meta.color,
        badgeText: name,
        summary: summarizeToolOutput(p.output, isErr),
        isError: isErr,
      };
    }
    case 'compaction': {
      const before = p.before_messages ?? '?';
      const after = p.after_messages ?? '?';
      return {
        tagLabel: meta.label,
        tagColor: meta.color,
        summary: `消息数 ${String(before)} → ${String(after)}`,
      };
    }
    case 'inbox_message': {
      const mode = typeof p.mode === 'string' ? p.mode : '';
      const content = typeof p.content === 'string' ? p.content : '';
      return {
        tagLabel: meta.label,
        tagColor: meta.color,
        badgeText: mode || undefined,
        summary: truncateLine(content, 95) || '收到追加消息',
      };
    }
    case 'error': {
      const errText = typeof p.error === 'string' ? p.error : JSON.stringify(p);
      return {
        tagLabel: meta.label,
        tagColor: meta.color,
        summary: truncateLine(errText, 95),
        isError: true,
      };
    }
    default:
      return {
        tagLabel: meta.label,
        tagColor: meta.color,
        summary: truncateLine(JSON.stringify(p), 95),
      };
  }
}

function formatReadableValue(raw: unknown): string {
  if (typeof raw === 'string') {
    const parsed = tryParseJson(raw);
    if (parsed !== raw) {
      return JSON.stringify(parsed, null, 2);
    }
    return raw;
  }
  return JSON.stringify(raw, null, 2);
}

function renderEventDetail(ev: AgentEvent) {
  const p = (ev.payload && typeof ev.payload === 'object' ? ev.payload : {}) as Record<string, unknown>;

  if (ev.type === 'tool_call') {
    const formatted = formatReadableValue(p.arguments ?? p);
    return (
      <div className="mendora-run-detail-body">
        <Typography.Text type="secondary" style={{ fontSize: 11.5 }}>
          调用参数{typeof p.id === 'string' && p.id ? ` (${p.id})` : ''}
        </Typography.Text>
        <pre className="mendora-run-detail-pre">{formatted}</pre>
      </div>
    );
  }

  if (ev.type === 'tool_result') {
    const formatted = formatReadableValue(p.output ?? p);
    return (
      <div className="mendora-run-detail-body">
        <Typography.Text type="secondary" style={{ fontSize: 11.5 }}>
          返回结果{typeof p.id === 'string' && p.id ? ` (${p.id})` : ''}
        </Typography.Text>
        <pre className="mendora-run-detail-pre">{formatted}</pre>
      </div>
    );
  }

  if (ev.type === 'llm_response') {
    const content = typeof p.content === 'string' ? p.content.trim() : '';
    const { content: _omitted, ...rest } = p;
    return (
      <div className="mendora-run-detail-body">
        {content && (
          <div>
            <Typography.Text type="secondary" style={{ fontSize: 11.5 }}>
              模型输出内容
            </Typography.Text>
            <pre className="mendora-run-detail-pre">{content}</pre>
          </div>
        )}
        <div>
          <Typography.Text type="secondary" style={{ fontSize: 11.5 }}>
            响应元信息
          </Typography.Text>
          <pre className="mendora-run-detail-pre">{JSON.stringify(rest, null, 2)}</pre>
        </div>
      </div>
    );
  }

  return (
    <div className="mendora-run-detail-body">
      <pre className="mendora-run-detail-pre">{JSON.stringify(ev.payload, null, 2)}</pre>
    </div>
  );
}

function isKeyStepEvent(ev: AgentEvent): boolean {
  if (ev.type === 'llm_request') return false;
  if (ev.type === 'llm_response') {
    const p = (ev.payload && typeof ev.payload === 'object' ? ev.payload : {}) as Record<string, unknown>;
    const content = typeof p.content === 'string' ? p.content.trim() : '';
    return content.length > 0;
  }
  return true;
}

export function AgentExecutionRecords({
  runs,
  selectedRunId,
  onSelectRun,
  events,
  loading,
}: AgentExecutionRecordsProps) {
  const [filterMode, setFilterMode] = useState<'all' | 'key'>('all');
  const [expandedIds, setExpandedIds] = useState<Record<string, boolean>>({});

  useEffect(() => {
    setExpandedIds({});
  }, [selectedRunId]);

  const keyEventsCount = useMemo(() => events.filter(isKeyStepEvent).length, [events]);
  const visibleEvents = useMemo(
    () => (filterMode === 'key' ? events.filter(isKeyStepEvent) : events),
    [events, filterMode],
  );

  const allExpanded = visibleEvents.length > 0 && visibleEvents.every((ev) => !!expandedIds[ev.id]);

  const toggleEvent = (id: string) => {
    setExpandedIds((prev) => ({ ...prev, [id]: !prev[id] }));
  };

  const toggleExpandAll = () => {
    if (allExpanded) {
      setExpandedIds({});
      return;
    }
    const next: Record<string, boolean> = {};
    for (const ev of visibleEvents) {
      next[ev.id] = true;
    }
    setExpandedIds(next);
  };

  if (runs.length === 0) {
    return <Typography.Text type="secondary">暂无 Agent 执行记录</Typography.Text>;
  }

  return (
    <Space direction="vertical" size={12} style={{ width: '100%' }}>
      <Space direction="vertical" size={8} style={{ width: '100%' }}>
        {runs.map((r) => {
          const isSelected = r.id === selectedRunId;
          const statusInfo = runStatusMeta[r.status] ?? { label: r.status, color: 'default' };
          const roleLabel = roleLabelMap[r.role] ?? r.role;
          const stopLabel = r.stop_reason ? (stopReasonLabelMap[r.stop_reason] ?? r.stop_reason) : '';
          const duration = formatDuration(r.started_at, r.ended_at);
          const startClock = formatClockTime(r.started_at);

          return (
            <div
              key={r.id}
              role="button"
              tabIndex={0}
              onClick={() => onSelectRun(r.id)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') {
                  e.preventDefault();
                  onSelectRun(r.id);
                }
              }}
              className={`mendora-run-card ${isSelected ? 'mendora-run-card--selected' : ''}`}
            >
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                <Space wrap size={6}>
                  <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                    {roleLabel}
                  </Tag>
                  <Typography.Text code style={{ fontSize: 12 }}>
                    {r.model || '-'}
                  </Typography.Text>
                  <Tag
                    color={statusInfo.color}
                    icon={
                      r.status === 'running' ? (
                        <SyncOutlined spin />
                      ) : r.status === 'completed' ? (
                        <CheckCircleOutlined />
                      ) : r.status === 'failed' ? (
                        <CloseCircleOutlined />
                      ) : (
                        <StopOutlined />
                      )
                    }
                    style={{ marginInlineEnd: 0 }}
                  >
                    {statusInfo.label}
                  </Tag>
                  {stopLabel && r.status !== 'running' && (
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      {stopLabel}
                    </Typography.Text>
                  )}
                </Space>
                <Space size={10} wrap>
                  <Typography.Text type="secondary" style={{ fontSize: 12, fontVariantNumeric: 'tabular-nums' }}>
                    Token ↑{r.tokens_in.toLocaleString()} / ↓{r.tokens_out.toLocaleString()}
                  </Typography.Text>
                  {(startClock || duration) && (
                    <Typography.Text type="secondary" style={{ fontSize: 12, fontVariantNumeric: 'tabular-nums' }}>
                      {startClock}
                      {duration ? ` · ${duration}` : ''}
                    </Typography.Text>
                  )}
                </Space>
              </div>
            </div>
          );
        })}
      </Space>

      <div
        style={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'center',
          gap: 8,
          flexWrap: 'wrap',
          paddingTop: 4,
          borderTop: '1px solid var(--mendora-border)',
        }}
      >
        <Segmented
          size="small"
          value={filterMode}
          onChange={(v) => setFilterMode(v as 'all' | 'key')}
          options={[
            { label: `全部步骤 (${events.length})`, value: 'all' },
            { label: `关键步骤 (${keyEventsCount})`, value: 'key' },
          ]}
        />
        {visibleEvents.length > 0 && (
          <Button
            size="small"
            type="text"
            icon={allExpanded ? <ShrinkOutlined /> : <ExpandAltOutlined />}
            onClick={toggleExpandAll}
          >
            {allExpanded ? '全部收起' : '全部展开'}
          </Button>
        )}
      </div>

      {loading && visibleEvents.length === 0 ? (
        <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
          正在加载执行步骤…
        </Typography.Text>
      ) : visibleEvents.length === 0 ? (
        <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
          {events.length === 0 ? '当前运行暂无执行步骤' : '当前筛选下无匹配步骤'}
        </Typography.Text>
      ) : (
        <div className="mendora-run-event-list">
          {visibleEvents.map((ev) => {
            const expanded = !!expandedIds[ev.id];
            const info = summarizeEvent(ev);
            const clock = formatClockTime(ev.created_at);

            return (
              <div
                key={ev.id}
                className={`mendora-run-event-item ${info.isError ? 'mendora-run-event-item--error' : ''} ${
                  expanded ? 'mendora-run-event-item--expanded' : ''
                }`}
              >
                <div
                  role="button"
                  tabIndex={0}
                  onClick={() => toggleEvent(ev.id)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' || e.key === ' ') {
                      e.preventDefault();
                      toggleEvent(ev.id);
                    }
                  }}
                  className="mendora-run-event-header"
                >
                  <span className="mendora-run-event-chevron">
                    {expanded ? <DownOutlined style={{ fontSize: 10 }} /> : <RightOutlined style={{ fontSize: 10 }} />}
                  </span>
                  <Typography.Text type="secondary" className="mendora-run-event-seq">
                    #{ev.seq}
                  </Typography.Text>
                  <Tag color={info.tagColor} style={{ marginInlineEnd: 0, flexShrink: 0 }}>
                    {info.tagLabel}
                  </Tag>
                  {info.badgeText && (
                    <Typography.Text code style={{ fontSize: 11.5, flexShrink: 0 }}>
                      {info.badgeText}
                    </Typography.Text>
                  )}
                  <span className="mendora-run-event-summary" title={info.summary}>
                    {info.summary}
                  </span>
                  {clock && (
                    <Typography.Text type="secondary" className="mendora-run-event-time">
                      {clock}
                    </Typography.Text>
                  )}
                </div>
                {expanded && renderEventDetail(ev)}
              </div>
            );
          })}
        </div>
      )}
    </Space>
  );
}
