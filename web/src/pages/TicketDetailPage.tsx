import {
  ArrowLeftOutlined,
  CheckCircleOutlined,
  DownloadOutlined,
  RobotOutlined,
  SendOutlined,
  StopOutlined,
  UploadOutlined,
} from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Checkbox,
  Col,
  Descriptions,
  Divider,
  Form,
  Input,
  Modal,
  Row,
  Select,
  Space,
  Tabs,
  Tag,
  Timeline,
  Typography,
  Upload,
  message,
} from 'antd';
import type { UploadFile } from 'antd/es/upload/interface';
import { useEffect, useState } from 'react';
import { useLocation, useNavigate, useParams } from 'react-router-dom';
import { api } from '../api/client';
import { AgentExecutionRecords } from '../components/AgentExecutionRecords';
import { CodeEditor } from '../components/CodeEditor';
import { ModelUsagePanel } from '../components/ModelUsagePanel';
import { HandlingModeTag, IssueKindTag, PriorityTag, TicketStatusTag, priorityLevel } from '../components/TicketBadges';
import type { AgentEvent } from '../types/domain';

function formatFileSize(size: number): string {
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
  return `${(size / 1024 / 1024).toFixed(1)} MB`;
}

function attachmentDisplayName(name: string): string {
  return name.replace(/^file_[0-9A-Z]{26}_/, '');
}

const timelineEventMeta: Record<string, { label: string; color: string }> = {
  im_message: { label: 'IM 消息', color: 'blue' },
  status_changed: { label: '状态变更', color: 'geekblue' },
  agent_note: { label: 'Agent 排查笔记', color: 'cyan' },
  agent_report: { label: 'Agent 回复', color: 'purple' },
  summary_updated: { label: '摘要更新', color: 'default' },
  tech_assist_requested: { label: '请求技术协助', color: 'orange' },
  tech_assist_replied: { label: '协作补充', color: 'green' },
  conclusion_set: { label: '结论更新', color: 'green' },
  human_relay_sent: { label: '人工代发回复', color: 'magenta' },
  issue_fixed: { label: '已标记修复', color: 'green' },
  kb_curated: { label: '知识库沉淀', color: 'gold' },
  notification_sent: { label: '通知已发送', color: 'default' },
  agent_budget_exhausted: { label: 'Agent 预算耗尽', color: 'red' },
  agent_run_unavailable: { label: 'Agent 暂不可用', color: 'red' },
  agent_outcome_missing: { label: '智能体未提交结论', color: 'orange' },
};

const statusLabelMap: Record<string, string> = {
  investigating: '排查中',
  waiting_info: '待补充',
  waiting_tech_assist: '待技术协助',
  confirmed_issue: '已确认问题',
  answered: '已答复',
  escalated: '已转人工',
  human_handling: '人工处理中',
  closed: '已关闭',
};

const closeOutcomes = [
  { value: 'resolved', label: '已解决' },
  { value: 'unresolved', label: '未解决' },
  { value: 'duplicate', label: '重复工单' },
  { value: 'invalid', label: '无需处理' },
];

const resolutionLabels: Record<string, string> = {
  ...Object.fromEntries(closeOutcomes.map(({ value, label }) => [value, label])),
  fixed: '已修复',
  manual: '人工关闭',
  reporter_confirmed: '提问人已确认解决',
  auto_closed: '已答复后自动归档',
  waiting_info_timeout: '未解决 · 等待补充超时',
};

const statusReasonMap: Record<string, string> = {
  dingtalk_dispatcher_created: '钉钉调度建单',
  'ticket created': '创建工单',
  auto_closed: '超时自动关闭',
};

function formatTimelineTime(value?: string): string {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
}

function summarizeTimelinePayload(type: string, raw: unknown): string | null {
  if (!raw || typeof raw !== 'object') return null;
  const p = raw as Record<string, unknown>;
  if (type === 'status_changed' && typeof p.to === 'string') {
    const toLabel = statusLabelMap[p.to] ?? p.to;
    const rawReason = typeof p.reason === 'string' ? p.reason : '';
    const reasonLabel = rawReason ? (statusReasonMap[rawReason] ?? rawReason) : '';
    if (p.action === 'return_to_ai' && p.human_collaboration && typeof p.human_collaboration === 'object') {
      const materials = p.human_collaboration as { posts?: number; attachments?: number };
      return `智能体继续处理 · 人工期间补充 ${materials.posts ?? 0} 条，附件 ${materials.attachments ?? 0} 个`;
    }
    if (p.action === 'close' && typeof p.resolution === 'string') {
      return `已关闭 · ${resolutionLabels[p.resolution] ?? p.resolution}`;
    }
    return `状态变更为 ${toLabel}${reasonLabel ? ` · ${reasonLabel}` : ''}`;
  }
  if (type === 'im_message' && typeof p.text === 'string') {
    const sender = typeof p.sender_name === 'string' && p.sender_name ? `${p.sender_name}: ` : '';
    return `${sender}${p.text}`;
  }
  if (type === 'human_relay_sent' && typeof p.content === 'string') {
    return `代发回复：${p.content}`;
  }
  if (type === 'tech_assist_requested' && Array.isArray(p.questions) && p.questions.length > 0) {
    return String(p.questions[0]);
  }
  if (type === 'tech_assist_replied') {
    const text = typeof p.content_md === 'string' ? p.content_md.trim() : '';
    const fileCount = Array.isArray(p.files) ? p.files.length : 0;
    return text || (fileCount > 0 ? `补充了 ${fileCount} 个附件` : null);
  }
  if ((type === 'agent_budget_exhausted' || type === 'agent_outcome_missing') && typeof p.message === 'string') {
    return p.message;
  }
  return null;
}

export function TicketDetailPage() {
  const { id = '' } = useParams();
  const location = useLocation();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [assistText, setAssistText] = useState('');
  const [assistFiles, setAssistFiles] = useState<UploadFile[]>([]);
  const [textPreviewName, setTextPreviewName] = useState('');
  const [outcomeDialog, setOutcomeDialog] = useState<'close' | 'edit'>();
  const [outcomeForm] = Form.useForm<{ resolution: string; human_conclusion_md?: string }>();
  const [fixModalOpen, setFixModalOpen] = useState(false);
  const [fixForm] = Form.useForm();
  const [relayModalOpen, setRelayModalOpen] = useState(false);
  const [relayForm] = Form.useForm();

  const { data: ticket } = useQuery({
    queryKey: ['ticket', id],
    queryFn: () => api.getTicket(id),
    enabled: !!id,
  });
  const { data: timeline } = useQuery({
    queryKey: ['ticket-timeline', id],
    queryFn: () => api.listTicketTimeline(id),
    enabled: !!id,
  });
  const { data: runs } = useQuery({
    queryKey: ['ticket-runs', id],
    queryFn: () => api.listAgentRuns(id),
    enabled: !!id,
  });
  const { data: assistFileList, error: assistFileError, isLoading: assistFilesLoading } = useQuery({
    queryKey: ['ticket-tech-assist-files', id],
    queryFn: () => api.listTechAssistFiles(id),
    enabled: !!id,
  });
  const textPreviewFile = assistFileList?.items.find((file) => file.name === textPreviewName && file.preview === 'text');
  const textPreview = useQuery({
    queryKey: ['ticket-tech-assist-text', id, textPreviewName],
    queryFn: () => api.readTechAssistText(id, textPreviewName),
    enabled: !!id && !!textPreviewFile,
  });

  const latestRun = runs?.items?.[0];
  const latestRunId = latestRun?.id ?? '';
  const [selectedRunId, setSelectedRunId] = useState('');
  const activeRunId = selectedRunId && runs?.items?.some((r) => r.id === selectedRunId) ? selectedRunId : latestRunId;
  const { data: runEvents, isLoading: runEventsLoading } = useQuery({
    queryKey: ['agent-events', activeRunId],
    queryFn: () => api.listAgentEvents(activeRunId),
    enabled: !!activeRunId,
  });
  const [liveEvents, setLiveEvents] = useState<AgentEvent[]>([]);

  useEffect(() => {
    setLiveEvents([]);
    if (!activeRunId || activeRunId !== latestRunId || latestRun?.status !== 'running') return;
    const es = new EventSource(`/api/v1/agent-runs/${activeRunId}/stream`, { withCredentials: true });
    function onEvent(e: MessageEvent<string>) {
      try {
        const parsed = JSON.parse(e.data) as AgentEvent;
        setLiveEvents((prev) => (prev.some((x) => x.id === parsed.id) ? prev : [...prev, parsed]));
      } catch {
        // ignore malformed heartbeat
      }
    }
    for (const type of ['llm_request', 'llm_response', 'tool_call', 'tool_result', 'compaction', 'inbox_message', 'error']) {
      es.addEventListener(type, onEvent as EventListener);
    }
    return () => es.close();
  }, [activeRunId, latestRunId, latestRun?.status]);

  const displayedEvents = activeRunId === latestRunId && liveEvents.length > 0 ? liveEvents : (runEvents?.items ?? []);

  const refreshAll = () => {
    qc.invalidateQueries({ queryKey: ['ticket', id] });
    qc.invalidateQueries({ queryKey: ['ticket-timeline', id] });
    qc.invalidateQueries({ queryKey: ['ticket-runs', id] });
    qc.invalidateQueries({ queryKey: ['ticket-model-usage', id] });
    qc.invalidateQueries({ queryKey: ['ticket-tech-assist-files', id] });
    qc.invalidateQueries({ queryKey: ['ticket-tech-assist-text', id] });
    qc.invalidateQueries({ queryKey: ['tickets'] });
  };

  const actionMut = useMutation({
    mutationFn: ({ action, reason, outcome }: {
      action: string; reason?: string; outcome?: { resolution: string; human_conclusion_md?: string };
    }) => api.ticketAction(id, action, reason, outcome),
    onSuccess: (updated, variables) => {
      qc.setQueryData(['ticket', id], updated);
      if (variables.action === 'close') setOutcomeDialog(undefined);
      message.success(variables.action === 'return_to_ai' ? '已交回智能体继续处理' : '工单状态已更新');
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const outcomeMut = useMutation({
    mutationFn: (content: string) => api.saveHumanConclusion(id, content),
    onSuccess: (updated) => {
      qc.setQueryData(['ticket', id], updated);
      setOutcomeDialog(undefined);
      message.success('已保存人工结论');
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const assistMut = useMutation({
    mutationFn: () => {
      const rawFiles: File[] = assistFiles.flatMap<File>((f) => f.originFileObj ? [f.originFileObj] : f instanceof File ? [f] : []);
      return api.submitTechAssist(id, assistText, rawFiles);
    },
    onSuccess: (res) => {
      qc.setQueryData(['ticket', id], res.ticket);
      message.success(res.message);
      setAssistText('');
      setAssistFiles([]);
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const fixMut = useMutation({
    mutationFn: (vals: { fixed_version: string; fix_ref?: string; note_md?: string; notify_reporter?: boolean }) =>
      api.markFixed(id, vals),
    onSuccess: () => {
      message.success('已记录解决版本');
      setFixModalOpen(false);
      fixForm.resetFields();
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const relayMut = useMutation({
    mutationFn: (content: string) => api.relayTicketReply(id, content),
    onSuccess: () => {
      message.success(ticket?.conversation_type === 'direct' ? '已代发到钉钉单聊' : '已代发到钉钉群');
      setRelayModalOpen(false);
      relayForm.resetFields();
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  if (!ticket) return <Card loading />;

  const aiConclusion = ticket.ai_conclusion;
  const hasAIConclusion = Boolean(aiConclusion?.evidence?.length && (aiConclusion.summary?.trim() || aiConclusion.user_advice?.trim()));
  const outcomeLabel = ticket.resolution ? (resolutionLabels[ticket.resolution] ?? ticket.resolution)
    : ticket.status === 'confirmed_issue' ? '已确认问题，待修复' : '';
  const showOutcomeDialog = (mode: 'close' | 'edit') => {
    outcomeForm.setFieldsValue({ resolution: undefined, human_conclusion_md: ticket.human_conclusion_md ?? '' });
    setOutcomeDialog(mode);
  };

  const sourceTag =
    ticket.source_channel === 'dingtalk' || (!!ticket.conversation_id && ticket.source_channel !== 'web') ? (
      ticket.conversation_type === 'direct' ? (
        <Tag color="purple">钉钉单聊</Tag>
      ) : (
        <Tag color="blue">钉钉群聊</Tag>
      )
    ) : (
      <Tag>Web</Tag>
    );

  const timelineItems = timeline?.items ?? [];
  const assistFilesItems = assistFileList?.items ?? [];
  const runItems = runs?.items ?? [];
  const fileCount = assistFilesItems.length;
  const collaborationPosts = timelineItems.filter((event) => event.type === 'tech_assist_replied');
  const canReturnToAgent = ticket.handling_mode === 'human' && (ticket.status === 'human_handling' || ticket.status === 'escalated');

  let latestWaitingInfo: { why?: string; questions: string[] } | null = null;
  for (let i = timelineItems.length - 1; i >= 0; i--) {
    const ev = timelineItems[i];
    if (ev.type === 'agent_report' && ev.payload && typeof ev.payload === 'object') {
      const p = ev.payload as { why?: unknown; questions?: unknown };
      const qs = Array.isArray(p.questions)
        ? p.questions.filter((q): q is string => typeof q === 'string' && q.trim() !== '')
        : [];
      if (qs.length > 0 || (typeof p.why === 'string' && p.why.trim() !== '')) {
        latestWaitingInfo = {
          why: typeof p.why === 'string' ? p.why.trim() : undefined,
          questions: qs,
        };
        break;
      }
    }
  }

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Card styles={{ body: { padding: '14px 20px' } }}>
        <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 16, flexWrap: 'wrap' }}>
          <div style={{ minWidth: 0 }}>
            <Button
              type="text"
              size="small"
              icon={<ArrowLeftOutlined />}
              onClick={() =>
                location.key !== 'default'
                  ? navigate(-1)
                  : navigate(`/projects/${ticket.project_id}?tab=tickets`)
              }
              style={{ paddingInline: 4, marginInlineStart: -4, marginBottom: 4 }}
            >
              返回
            </Button>
            <Typography.Title level={4} style={{ margin: 0 }}>
              {ticket.title}
            </Typography.Title>
            <Space wrap size={[6, 6]} style={{ marginTop: 8 }}>
              <Typography.Text strong style={{ color: '#4f46e5', fontSize: 15 }}>
                {ticket.number}
              </Typography.Text>
              <TicketStatusTag status={ticket.status} />
              <HandlingModeTag mode={ticket.handling_mode} />
              <IssueKindTag kind={ticket.issue_kind} />
              {sourceTag}
            </Space>
          </div>
          <Space wrap size={[8, 8]} style={{ marginLeft: 'auto', justifyContent: 'flex-end' }}>
            {ticket.handling_mode === 'ai' && ticket.status !== 'closed' && (
              <Button
                danger
                icon={<StopOutlined />}
                loading={actionMut.isPending}
                onClick={() => actionMut.mutate({ action: 'takeover', reason: '转为人工处理，停止自动回复' })}
              >
                转为人工处理
              </Button>
            )}
            {canReturnToAgent && (
              <Button
                type="primary"
                icon={<RobotOutlined />}
                loading={actionMut.isPending}
                disabled={assistMut.isPending}
                onClick={() => actionMut.mutate({ action: 'return_to_ai' })}
              >
                智能体继续处理
              </Button>
            )}
            {(ticket.status === 'confirmed_issue' || ticket.status === 'human_handling') && (
              <Button type={canReturnToAgent ? 'default' : 'primary'} icon={<CheckCircleOutlined />} onClick={() => setFixModalOpen(true)}>
                标记已修复
              </Button>
            )}
            {ticket.conversation_id && (
              <Button icon={<SendOutlined />} onClick={() => setRelayModalOpen(true)}>
                {ticket.conversation_type === 'direct' ? '代发回复到钉钉单聊' : '代发回复到钉钉群'}
              </Button>
            )}
            {ticket.status !== 'closed' ? (
              <Button onClick={() => showOutcomeDialog('close')}>关闭工单</Button>
            ) : (
              <Button onClick={() => actionMut.mutate({ action: 'reopen' })}>重开工单</Button>
            )}
            <Button icon={<DownloadOutlined />} href={`/api/v1/tickets/${ticket.id}/export`}>
              导出 Zip
            </Button>
          </Space>
        </div>
      </Card>

      {canReturnToAgent && (
        <Alert type="warning" showIcon message="当前工单由人工处理。协作补充会在恢复智能体处理时一并交给智能体。" />
      )}

      <Row gutter={[16, 16]} align="top">
        <Col xs={24} xl={16}>
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <Card title="处理结果" extra={
              <Button type="link" onClick={() => showOutcomeDialog('edit')}>
                {ticket.human_conclusion_md ? '编辑人工结论' : '填写人工结论'}
              </Button>
            }>
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                {outcomeLabel && <Typography.Text strong>{outcomeLabel}</Typography.Text>}
                {ticket.fixed_version && <Typography.Text>修复版本 {ticket.fixed_version}</Typography.Text>}
                {ticket.human_conclusion_md?.trim() ? (
                  <Typography.Paragraph style={{ margin: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                    {ticket.human_conclusion_md}
                  </Typography.Paragraph>
                ) : (aiConclusion?.summary?.trim() || aiConclusion?.user_advice?.trim()) ? (
                  <Typography.Paragraph style={{ margin: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                    {aiConclusion.summary?.trim() || aiConclusion.user_advice}
                  </Typography.Paragraph>
                ) : !ticket.fixed_version && ticket.resolution !== 'waiting_info_timeout' && (
                  <Typography.Text type="secondary">
                    {ticket.status === 'closed' ? '这张工单关闭时未记录结论。' : '暂无处理结论。'}
                  </Typography.Text>
                )}
              </Space>
            </Card>
            {ticket.status === 'waiting_info' && latestWaitingInfo && (
              <Card title="待补充信息">
                <Alert
                  type="warning"
                  showIcon
                  message="AI 排查需要以下补充信息"
                  description={
                    <Space direction="vertical" size={8} style={{ width: '100%', marginTop: 4 }}>
                      {latestWaitingInfo.questions.length > 0 && (
                        <ol style={{ paddingLeft: 20, margin: 0 }}>
                          {latestWaitingInfo.questions.map((q, idx) => (
                            <li key={idx} style={{ marginBottom: 4 }}>
                              {q}
                            </li>
                          ))}
                        </ol>
                      )}
                      {latestWaitingInfo.why && (
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          说明：{latestWaitingInfo.why}
                        </Typography.Text>
                      )}
                    </Space>
                  }
                />
              </Card>
            )}
            {ticket.ai_conclusion && (
              <Card title="结论与证据">
                <Alert
                  type="success"
                  showIcon
                  message="给提问人的回复"
                  description={ticket.ai_conclusion.user_advice}
                  style={{ marginBottom: 14 }}
                />
                <Typography.Text strong>技术说明</Typography.Text>
                <Typography.Paragraph style={{ marginTop: 4 }}>{ticket.ai_conclusion.root_cause}</Typography.Paragraph>
                <Typography.Text strong>证据（{ticket.ai_conclusion.evidence?.length ?? 0} 条）</Typography.Text>
                <ul style={{ paddingLeft: 18, marginTop: 6, marginBottom: 0 }}>
                  {(ticket.ai_conclusion.evidence ?? []).map((e, idx) => (
                    <li key={idx} style={{ marginBottom: 6 }}>
                      <Space wrap size={6}>
                        <Tag>{e.type}</Tag>
                        {e.repo && (
                          <Tag className="mendora-tag-wrap" color="default">
                            {e.repo}/{e.path}:{e.lines}@{e.commit}
                          </Tag>
                        )}
                        {e.file_id && <Tag className="mendora-tag-wrap">file:{e.file_id} ({e.lines})</Tag>}
                      </Space>
                      {e.excerpt && (
                        <div style={{ color: 'var(--mendora-muted)', fontSize: 12, marginTop: 2 }}>{e.excerpt}</div>
                      )}
                    </li>
                  ))}
                </ul>
              </Card>
            )}

            <Card>
              <Tabs
                defaultActiveKey="assist"
                items={[
                  {
                    key: 'assist',
                    label: `协作与附件${fileCount > 0 ? ` (${fileCount})` : ''}`,
                    children: (
                      <Space direction="vertical" size={16} style={{ width: '100%' }}>
                        {ticket.status !== 'closed' && (
                          <div>
                            {ticket.tech_assist_prompt && (
                              <Alert
                                type="info"
                                showIcon
                                message="请补充以下信息"
                                description={ticket.tech_assist_prompt}
                                style={{ marginBottom: 12 }}
                              />
                            )}
                            <Input.TextArea
                              aria-label="补充说明"
                              value={assistText}
                              onChange={(event) => setAssistText(event.target.value)}
                              autoSize={{ minRows: 3, maxRows: 10 }}
                              placeholder="补充现象、排查进展或日志说明"
                            />
                            <div
                              style={{
                                marginTop: 12,
                                display: 'flex',
                                justifyContent: 'space-between',
                                alignItems: 'center',
                                gap: 10,
                                flexWrap: 'wrap',
                              }}
                            >
                              <Upload
                                multiple
                                beforeUpload={() => false}
                                fileList={assistFiles}
                                onChange={({ fileList }) => setAssistFiles(fileList)}
                              >
                                <Button icon={<UploadOutlined />}>上传日志、配置或截图</Button>
                              </Upload>
                              <Button
                                type="primary"
                                icon={<SendOutlined />}
                                loading={assistMut.isPending}
                                disabled={actionMut.isPending || (!assistText.trim() && assistFiles.length === 0)}
                                onClick={() => assistMut.mutate()}
                              >
                                {ticket.handling_mode === 'human' ? '提交补充' : '提交并通知智能体'}
                              </Button>
                            </div>
                          </div>
                        )}

                        {collaborationPosts.length > 0 && (
                          <Space direction="vertical" size={8} style={{ width: '100%' }}>
                            {[...collaborationPosts].reverse().map((event) => {
                              const payload = event.payload as { user_name?: string; content_md?: string; files?: string[] } | undefined;
                              return (
                                <Card key={event.id} size="small">
                                  <Space direction="vertical" size={6} style={{ width: '100%' }}>
                                    <Space wrap>
                                      <Typography.Text strong>{payload?.user_name || event.actor.replace(/^human:/, '')}</Typography.Text>
                                      <Typography.Text type="secondary">{formatTimelineTime(event.created_at)}</Typography.Text>
                                    </Space>
                                    {payload?.content_md?.trim() && (
                                      <Typography.Text style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                                        {payload.content_md}
                                      </Typography.Text>
                                    )}
                                    {!!payload?.files?.length && (
                                      <Space wrap>
                                        {payload.files.map((name, index) => (
                                          <Button key={`${name}-${index}`} size="small" icon={<DownloadOutlined />}
                                            href={api.techAssistFileURL(id, name)} download={attachmentDisplayName(name)}>
                                            {attachmentDisplayName(name)}
                                          </Button>
                                        ))}
                                      </Space>
                                    )}
                                  </Space>
                                </Card>
                              );
                            })}
                          </Space>
                        )}

                        <div>
                          <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
                            工单附件
                          </Typography.Text>
                          {assistFileError instanceof Error ? (
                            <Typography.Text type="danger">{assistFileError.message}</Typography.Text>
                          ) : assistFilesLoading ? (
                            <Typography.Text type="secondary">正在读取附件…</Typography.Text>
                          ) : fileCount === 0 ? (
                            <Typography.Text type="secondary">暂无工单附件</Typography.Text>
                          ) : (
                            <Space direction="vertical" size={12} style={{ width: '100%' }}>
                              {assistFilesItems.map((file) => (
                                <div
                                  key={file.name}
                                  style={{
                                    padding: 10,
                                    border: '1px solid var(--mendora-border)',
                                    borderRadius: 8,
                                    background: 'var(--mendora-surface-subtle)',
                                  }}
                                >
                                  <Space wrap>
                                    <Typography.Text style={{ wordBreak: 'break-all' }}>{attachmentDisplayName(file.name)}</Typography.Text>
                                    <Typography.Text type="secondary">{formatFileSize(file.size)}</Typography.Text>
                                    {file.preview === 'text' && (
                                      <Button
                                        size="small"
                                        onClick={() =>
                                          setTextPreviewName((current) => (current === file.name ? '' : file.name))
                                        }
                                      >
                                        {textPreviewName === file.name ? '收起' : '预览'}
                                      </Button>
                                    )}
                                    <Button
                                      size="small"
                                      icon={<DownloadOutlined />}
                                      href={api.techAssistFileURL(id, file.name)}
                                      download={file.name}
                                    >
                                      下载
                                    </Button>
                                  </Space>
                                  {file.preview === 'image' && (
                                    <img
                                      alt={file.name}
                                      loading="lazy"
                                      src={api.techAssistFileURL(id, file.name)}
                                      style={{ display: 'block', maxWidth: '100%', maxHeight: 360, marginTop: 8, objectFit: 'contain' }}
                                    />
                                  )}
                                  {file.name === textPreviewName && file.preview === 'text' && (
                                    textPreview.isFetching ? (
                                      <Typography.Text type="secondary">正在加载预览…</Typography.Text>
                                    ) : textPreview.error instanceof Error ? (
                                      <Typography.Text type="danger">{textPreview.error.message}</Typography.Text>
                                    ) : (
                                      <pre className="mendora-json-pre">{textPreview.data}</pre>
                                    )
                                  )}
                                </div>
                              ))}
                            </Space>
                          )}
                        </div>
                      </Space>
                    ),
                  },
                  {
                    key: 'timeline',
                    label: `工单时间线 (${timelineItems.length})`,
                    children:
                      timelineItems.length === 0 ? (
                        <Typography.Text type="secondary">暂无时间线记录</Typography.Text>
                      ) : (
                        <Timeline
                          items={timelineItems.map((ev) => {
                            const summaryText = summarizeTimelinePayload(ev.type, ev.payload);
                            const meta = timelineEventMeta[ev.type] ?? { label: ev.type, color: 'geekblue' };
                            const timeText = formatTimelineTime(ev.created_at);
                            return {
                              children: (
                                <div>
                                  <div
                                    style={{
                                      display: 'flex',
                                      justifyContent: 'space-between',
                                      alignItems: 'center',
                                      flexWrap: 'wrap',
                                      gap: 6,
                                    }}
                                  >
                                    <Space wrap size={6}>
                                      <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>
                                        {meta.label}
                                      </Tag>
                                      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                                        {ev.actor}
                                      </Typography.Text>
                                    </Space>
                                    {timeText && (
                                      <Typography.Text
                                        type="secondary"
                                        style={{ fontSize: 12, fontVariantNumeric: 'tabular-nums' }}
                                      >
                                        {timeText}
                                      </Typography.Text>
                                    )}
                                  </div>
                                  {summaryText && (
                                    <Typography.Paragraph style={{ margin: '6px 0 4px', fontSize: 13 }}>
                                      {summaryText}
                                    </Typography.Paragraph>
                                  )}
                                  <pre className="mendora-json-pre">{JSON.stringify(ev.payload, null, 2)}</pre>
                                </div>
                              ),
                            };
                          })}
                        />
                      ),
                  },
                  {
                    key: 'runs',
                    label: (
                      <Space size={4}>
                        <RobotOutlined />
                        <span>执行记录 ({runItems.length})</span>
                      </Space>
                    ),
                    children: (
                      <AgentExecutionRecords
                        runs={runItems}
                        selectedRunId={activeRunId}
                        onSelectRun={setSelectedRunId}
                        events={displayedEvents}
                        loading={runEventsLoading}
                      />
                    ),
                  },
                ]}
              />
            </Card>
          </Space>
        </Col>

        <Col xs={24} xl={8}>
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <Card title="工单属性">
            <Descriptions column={1} size="small">
              <Descriptions.Item label="来源渠道">{sourceTag}</Descriptions.Item>
              <Descriptions.Item label="上报人">{ticket.reporter_name || '-'}</Descriptions.Item>
              {ticket.participants && ticket.participants.length > 0 && (
                <Descriptions.Item label="相关讨论人">
                  <Space wrap size={4}>
                    {ticket.participants.map((p) => (
                      <Tag key={p.id} style={{ marginInlineEnd: 0 }}>
                        {p.name || p.id}
                      </Tag>
                    ))}
                  </Space>
                </Descriptions.Item>
              )}
              <Descriptions.Item label="优先级">
                <Space size={8}>
                  <PriorityTag priority={ticket.priority} />
                  <Typography.Text type="secondary">
                    {priorityLevel(ticket.priority).name}：{priorityLevel(ticket.priority).rule}
                  </Typography.Text>
                </Space>
              </Descriptions.Item>
              <Descriptions.Item label="分类">{ticket.category}</Descriptions.Item>
              <Descriptions.Item label="认领人">{ticket.assignee_name || '-'}</Descriptions.Item>
              <Descriptions.Item label="影响版本">{ticket.affected_version || '-'}</Descriptions.Item>
              <Descriptions.Item label="解决版本">{ticket.fixed_version || '-'}</Descriptions.Item>
              <Descriptions.Item label="修复说明">{ticket.fix_ref || '-'}</Descriptions.Item>
            </Descriptions>
            {ticket.repo_snapshots && ticket.repo_snapshots.length > 0 && (
              <>
                <Divider style={{ margin: '12px 0' }} />
                <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
                  建单时的代码版本
                </Typography.Text>
                <Space direction="vertical" size={6} style={{ width: '100%' }}>
                  {ticket.repo_snapshots.map((s, i) => (
                    <Tag key={i} className="mendora-tag-wrap" style={{ marginInlineEnd: 0 }}>
                      {s.repo_name} ({s.branch}@{s.commit_sha})
                    </Tag>
                  ))}
                </Space>
              </>
            )}
            </Card>
            <Card title="模型消耗">
              <ModelUsagePanel
                ticketId={id}
                footnote="只统计这张工单的工单 Agent。调度 Agent 的消耗记在系统设置的模型用量里，不记在工单上。"
              />
            </Card>
          </Space>
        </Col>
      </Row>

      <Modal
        title={outcomeDialog === 'close' ? '记录处理结果并关闭' : '人工结论'}
        open={!!outcomeDialog}
        forceRender
        onCancel={() => setOutcomeDialog(undefined)}
        onOk={() => outcomeForm.submit()}
        okText={outcomeDialog === 'close' ? '保存并关闭' : '保存结论'}
        confirmLoading={actionMut.isPending || outcomeMut.isPending}
      >
        <Form form={outcomeForm} layout="vertical" preserve={false} onFinish={(outcome) => {
          if (outcomeDialog === 'close') {
            actionMut.mutate({ action: 'close', outcome });
          } else {
            outcomeMut.mutate(outcome.human_conclusion_md ?? '');
          }
        }}>
          {outcomeDialog === 'close' && (
            <Form.Item name="resolution" label="处理结果" rules={[{ required: true, message: '请选择处理结果' }]}>
              <Select options={closeOutcomes} placeholder="请选择处理结果" />
            </Form.Item>
          )}
          <Form.Item name="human_conclusion_md" label="处理结论" dependencies={['resolution']} rules={[
            ({ getFieldValue }) => ({
              validator: (_, value?: string) => {
                if (value?.trim() || (outcomeDialog === 'close' && getFieldValue('resolution') === 'resolved' && hasAIConclusion)) {
                  return Promise.resolve();
                }
                return Promise.reject(new Error('请填写处理结论，说明结果和原因'));
              },
            }),
          ]}>
            <Input.TextArea rows={4} placeholder="记录怎么处理、验证结果，或未解决的原因" />
          </Form.Item>
          {outcomeDialog === 'close' && hasAIConclusion && (
            <Typography.Text type="secondary">选择已解决时，可以沿用已有的 AI 结论。</Typography.Text>
          )}
        </Form>
      </Modal>

      <Modal
        title="标记已修复"
        open={fixModalOpen}
        onCancel={() => setFixModalOpen(false)}
        onOk={() => fixForm.submit()}
        confirmLoading={fixMut.isPending}
      >
        <Form form={fixForm} layout="vertical" onFinish={(v) => fixMut.mutate(v)}>
          <Form.Item name="fixed_version" label="解决版本" rules={[{ required: true, message: '请填写解决版本，例如 v2.4.1' }]}>
            <Input placeholder="例如 v2.4.1" />
          </Form.Item>
          <Form.Item name="fix_ref" label="修复记录（可选）">
            <Input placeholder="例如提交号或发布单号" />
          </Form.Item>
          <Form.Item name="note_md" label="修复说明（记入知识库）">
            <CodeEditor placeholder="说明原因和修复内容" />
          </Form.Item>
          <Form.Item name="notify_reporter" valuePropName="checked" initialValue={false}>
            <Checkbox>在原群通知提问人</Checkbox>
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title={ticket.conversation_type === 'direct' ? '代发回复到钉钉单聊' : '代发回复到钉钉群'}
        open={relayModalOpen}
        onCancel={() => setRelayModalOpen(false)}
        onOk={() => relayForm.submit()}
        confirmLoading={relayMut.isPending}
      >
        <Form form={relayForm} layout="vertical" onFinish={(v: { content: string }) => relayMut.mutate(v.content)}>
          <Form.Item
            name="content"
            label="回复内容"
            rules={[{ required: true, message: ticket.conversation_type === 'direct' ? '请输入要代发给提问人单聊的内容' : '请输入要代发到钉钉群的内容' }]}
          >
            <Input.TextArea
              rows={4}
              placeholder={ticket.conversation_type === 'direct' ? '面向提问人的单聊回复或处理进展' : '面向群内提问人的说明或处理进展'}
            />
          </Form.Item>
        </Form>
      </Modal>
    </Space>
  );
}
