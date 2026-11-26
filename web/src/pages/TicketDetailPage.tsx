import {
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
  Space,
  Tag,
  Timeline,
  Typography,
  Upload,
  message,
} from 'antd';
import type { UploadFile } from 'antd/es/upload/interface';
import { useEffect, useState } from 'react';
import { useParams } from 'react-router-dom';
import { api } from '../api/client';
import { CodeEditor } from '../components/CodeEditor';
import { HandlingModeTag, IssueKindTag, TicketStatusTag } from '../components/TicketBadges';
import type { AgentEvent } from '../types/domain';

function formatFileSize(size: number): string {
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
  return `${(size / 1024 / 1024).toFixed(1)} MB`;
}

export function TicketDetailPage() {
  const { id = '' } = useParams();
  const qc = useQueryClient();
  const [assistText, setAssistText] = useState('');
  const [assistFiles, setAssistFiles] = useState<UploadFile[]>([]);
  const [textPreviewName, setTextPreviewName] = useState('');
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
  const { data: runEvents } = useQuery({
    queryKey: ['agent-events', latestRunId],
    queryFn: () => api.listAgentEvents(latestRunId),
    enabled: !!latestRunId,
  });
  const [liveEvents, setLiveEvents] = useState<AgentEvent[]>([]);

  useEffect(() => {
    setLiveEvents([]);
    if (!latestRunId || latestRun?.status !== 'running') return;
    const es = new EventSource(`/api/v1/agent-runs/${latestRunId}/stream`, { withCredentials: true });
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
  }, [latestRunId, latestRun?.status]);

  const displayedEvents = liveEvents.length > 0 ? liveEvents : (runEvents?.items ?? []);

  const refreshAll = () => {
    qc.invalidateQueries({ queryKey: ['ticket', id] });
    qc.invalidateQueries({ queryKey: ['ticket-timeline', id] });
    qc.invalidateQueries({ queryKey: ['ticket-runs', id] });
    qc.invalidateQueries({ queryKey: ['ticket-tech-assist-files', id] });
    qc.invalidateQueries({ queryKey: ['ticket-tech-assist-text', id] });
    qc.invalidateQueries({ queryKey: ['tickets'] });
  };

  const actionMut = useMutation({
    mutationFn: ({ action, reason }: { action: string; reason?: string }) => api.ticketAction(id, action, reason),
    onSuccess: () => {
      message.success('工单状态已更新');
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const assistMut = useMutation({
    mutationFn: () => {
      const rawFiles: File[] = assistFiles.flatMap((f) => (f.originFileObj ? [f.originFileObj as File] : []));
      return api.submitTechAssist(id, assistText, rawFiles);
    },
    onSuccess: (res) => {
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
      message.success('已代发到钉钉群');
      setRelayModalOpen(false);
      relayForm.resetFields();
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  if (!ticket) return <Card loading />;

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Card>
        <Row justify="space-between" align="middle">
          <Col>
            <Space wrap>
              <Typography.Title level={4} style={{ margin: 0 }}>
                {ticket.number} · {ticket.title}
              </Typography.Title>
              <TicketStatusTag status={ticket.status} />
              <HandlingModeTag mode={ticket.handling_mode} />
              <IssueKindTag kind={ticket.issue_kind} />
            </Space>
          </Col>
          <Col>
            <Space>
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
              {(ticket.status === 'confirmed_issue' || ticket.status === 'human_handling') && (
                <Button type="primary" icon={<CheckCircleOutlined />} onClick={() => setFixModalOpen(true)}>
                  标记已修复
                </Button>
              )}
              {ticket.conversation_id && (
                <Button icon={<SendOutlined />} onClick={() => setRelayModalOpen(true)}>
                  代发回复到钉钉群
                </Button>
              )}
              {ticket.status !== 'closed' ? (
                <Button onClick={() => actionMut.mutate({ action: 'close' })}>关闭工单</Button>
              ) : (
                <Button onClick={() => actionMut.mutate({ action: 'reopen' })}>重开工单</Button>
              )}
              <Button icon={<DownloadOutlined />} href={`/api/v1/tickets/${ticket.id}/export`}>
                导出 Zip
              </Button>
            </Space>
          </Col>
        </Row>
      </Card>

      {ticket.handling_mode === 'human' && (
        <Alert
          type="warning"
          showIcon
          message="当前工单由人工处理，自动回复已停止。之后的消息仍会保存。"
        />
      )}

      <Row gutter={16} align="top">
        {/* 左栏：时间线与技术协助 */}
        <Col span={9}>
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            {ticket.handling_mode === 'ai' && ticket.status !== 'closed' && (
              <Card
                title="技术协助区"
                styles={{ header: { background: ticket.status === 'waiting_tech_assist' ? '#f9f0ff' : undefined } }}
              >
                {ticket.tech_assist_prompt && (
                  <Alert
                    type="info"
                    showIcon
                    message="请补充以下信息"
                    description={ticket.tech_assist_prompt}
                    style={{ marginBottom: 12 }}
                  />
                )}
                <CodeEditor
                  value={assistText}
                  onChange={setAssistText}
                  placeholder="补充说明、排查结论或配置，仅内部可见"
                />
                <div style={{ marginTop: 12, display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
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
                    onClick={() => assistMut.mutate()}
                  >
                    提交并继续排查
                  </Button>
                </div>
              </Card>
            )}

            <Card title="技术协助文件">
              {assistFileError instanceof Error ? (
                <Typography.Text type="danger">{assistFileError.message}</Typography.Text>
              ) : assistFilesLoading ? (
                <Typography.Text type="secondary">正在读取协助文件…</Typography.Text>
              ) : (assistFileList?.items ?? []).length === 0 ? (
                <Typography.Text type="secondary">暂无技术协助文件</Typography.Text>
              ) : (
                <Space direction="vertical" size={12} style={{ width: '100%' }}>
                  {assistFileList?.items.map((file) => (
                    <div key={file.name}>
                      <Space wrap>
                        <Typography.Text style={{ wordBreak: 'break-all' }}>{file.name}</Typography.Text>
                        <Typography.Text type="secondary">{formatFileSize(file.size)}</Typography.Text>
                        {file.preview === 'text' && (
                          <Button size="small" onClick={() => setTextPreviewName((current) => (current === file.name ? '' : file.name))}>
                            {textPreviewName === file.name ? '收起' : '预览'}
                          </Button>
                        )}
                        <Button size="small" icon={<DownloadOutlined />} href={api.techAssistFileURL(id, file.name)} download={file.name}>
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
                          <pre style={{ fontSize: 12, background: '#fafafa', padding: 8, borderRadius: 6, marginTop: 8, overflowX: 'auto', whiteSpace: 'pre-wrap' }}>
                            {textPreview.data}
                          </pre>
                        )
                      )}
                    </div>
                  ))}
                </Space>
              )}
            </Card>

            <Card title="工单时间线">
              <Timeline
                items={(timeline?.items ?? []).map((ev) => ({
                  children: (
                    <div>
                      <Space>
                        <Tag>{ev.type}</Tag>
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          {ev.actor}
                        </Typography.Text>
                      </Space>
                      <pre style={{ fontSize: 12, background: '#fafafa', padding: 8, borderRadius: 6, marginTop: 4, overflowX: 'auto' }}>
                        {JSON.stringify(ev.payload, null, 2)}
                      </pre>
                    </div>
                  ),
                }))}
              />
            </Card>
          </Space>
        </Col>

        {/* 中栏：结论与执行记录 */}
        <Col span={9}>
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            {ticket.ai_conclusion && (
              <Card title="结论与证据">
                <Alert
                  type="success"
                  showIcon
                  message="给提问人的回复"
                  description={ticket.ai_conclusion.user_advice}
                  style={{ marginBottom: 12 }}
                />
                <Divider style={{ margin: '12px 0' }} />
                <Typography.Text strong>技术说明</Typography.Text>
                <Typography.Paragraph style={{ marginTop: 4 }}>{ticket.ai_conclusion.root_cause}</Typography.Paragraph>
                <Typography.Text strong>证据（{ticket.ai_conclusion.evidence.length} 条）</Typography.Text>
                <ul style={{ paddingLeft: 18, marginTop: 6 }}>
                  {ticket.ai_conclusion.evidence.map((e, idx) => (
                    <li key={idx} style={{ marginBottom: 4 }}>
                      <Tag>{e.type}</Tag>
                      {e.repo && <code>{e.repo}/{e.path}:{e.lines}@{e.commit}</code>}
                      {e.file_id && <code>file:{e.file_id} ({e.lines})</code>}
                      {e.excerpt && <div style={{ color: '#595959', fontSize: 12 }}>{e.excerpt}</div>}
                    </li>
                  ))}
                </ul>
              </Card>
            )}

            <Card title={<Space><RobotOutlined /><span>执行记录</span></Space>}>
              {(runs?.items ?? []).length === 0 ? (
                <Typography.Text type="secondary">暂无执行记录</Typography.Text>
              ) : (
                <Space direction="vertical" style={{ width: '100%' }}>
                  {runs?.items.map((r) => (
                    <div key={r.id} style={{ padding: 8, background: '#fafafa', borderRadius: 6 }}>
                      <Space wrap>
                        <Tag color="blue">{r.role}</Tag>
                        <Typography.Text code>{r.model}</Typography.Text>
                        <Tag>{r.status}</Tag>
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          Tokens: {r.tokens_in} / {r.tokens_out}
                        </Typography.Text>
                      </Space>
                    </div>
                  ))}
                  {displayedEvents.map((ev) => (
                    <div key={ev.id} style={{ borderLeft: '3px solid #1677ff', paddingLeft: 10 }}>
                      <Typography.Text strong style={{ fontSize: 12 }}>
                        #{ev.seq} {ev.type}
                      </Typography.Text>
                      <pre style={{ fontSize: 11, margin: '4px 0', background: '#f5f5f5', padding: 6, overflowX: 'auto' }}>
                        {JSON.stringify(ev.payload, null, 2)}
                      </pre>
                    </div>
                  ))}
                </Space>
              )}
            </Card>
          </Space>
        </Col>

        {/* 右栏：工单属性 */}
        <Col span={6}>
          <Card title="工单属性">
            <Descriptions column={1} size="small">
              <Descriptions.Item label="上报人">{ticket.reporter_name || '-'}</Descriptions.Item>
              <Descriptions.Item label="优先级">{ticket.priority}</Descriptions.Item>
              <Descriptions.Item label="分类">{ticket.category}</Descriptions.Item>
              <Descriptions.Item label="认领人">{ticket.assignee_name || '-'}</Descriptions.Item>
              <Descriptions.Item label="影响版本">{ticket.affected_version || '-'}</Descriptions.Item>
              <Descriptions.Item label="解决版本">{ticket.fixed_version || '-'}</Descriptions.Item>
              <Descriptions.Item label="修复说明">{ticket.fix_ref || '-'}</Descriptions.Item>
            </Descriptions>
            {ticket.repo_snapshots && ticket.repo_snapshots.length > 0 && (
              <>
                <Divider style={{ margin: '12px 0' }} />
                <Typography.Text strong>建单时的代码版本</Typography.Text>
                <div style={{ marginTop: 6 }}>
                  {ticket.repo_snapshots.map((s, i) => (
                    <Tag key={i} style={{ marginBottom: 4 }}>
                      {s.repo_name} ({s.branch}@{s.commit_sha})
                    </Tag>
                  ))}
                </div>
              </>
            )}
          </Card>
        </Col>
      </Row>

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
        title="代发回复到钉钉群"
        open={relayModalOpen}
        onCancel={() => setRelayModalOpen(false)}
        onOk={() => relayForm.submit()}
        confirmLoading={relayMut.isPending}
      >
        <Form form={relayForm} layout="vertical" onFinish={(v: { content: string }) => relayMut.mutate(v.content)}>
          <Form.Item name="content" label="回复内容" rules={[{ required: true, message: '请输入要代发到钉钉群的内容' }]}>
            <Input.TextArea rows={4} placeholder="面向群内提问人的说明或处理进展" />
          </Form.Item>
        </Form>
      </Modal>
    </Space>
  );
}
