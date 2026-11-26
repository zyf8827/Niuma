import {
  ArrowLeftOutlined,
  PlusOutlined,
  RollbackOutlined,
  SaveOutlined,
  SyncOutlined,
} from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Col,
  ConfigProvider,
  Form,
  Input,
  InputNumber,
  List,
  Modal,
  Popconfirm,
  Row,
  Select,
  Space,
  Switch,
  Table,
  Tabs,
  Tag,
  Typography,
  message,
} from 'antd';
import { useEffect, useState } from 'react';
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { CodeEditor } from '../components/CodeEditor';
import { ProjectReposPanel } from '../components/ProjectReposPanel';
import { HandlingModeTag, IssueKindTag, TicketStatusTag } from '../components/TicketBadges';
import { ProjectKBPanel } from '../components/kb/ProjectKBPanel';
import type { AgentRole, ModelKind, ProjectAgentConfig, Ticket } from '../types/domain';

function DingTalkCallback({ projectID, publicBaseURL }: { projectID: string; publicBaseURL?: string }) {
  const origin = (publicBaseURL ?? '').trim().replace(/\/$/, '');
  const callbackURL = origin ? `${origin}/api/v1/webhooks/dingtalk/${projectID}` : '';
  return (
    <div style={{ marginTop: 12 }}>
      {callbackURL ? (
        <Typography.Paragraph style={{ marginBottom: 4 }} copyable={{ text: callbackURL }}>
          钉钉回调地址：{callbackURL}
        </Typography.Paragraph>
      ) : (
        <Typography.Paragraph type="secondary" style={{ marginBottom: 4 }}>
          尚未设置对外地址，这里不会生成钉钉回调地址。管理员可在系统设置的「IM 与附件」里填写。
        </Typography.Paragraph>
      )}
      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
        这个地址目前只接收并记录回调，消息还不会建单，也不会进入调度。
      </Typography.Text>
    </div>
  );
}

const ROLE_LABELS: Record<AgentRole, string> = {
  dispatcher: '调度 Agent',
  ticket: '工单 Agent',
  curator: '总结 Agent',
  memory_reflect: '记忆反思',
  kb_migrator: '知识库导入',
};

export function ProjectDetailPage() {
  const { projectId = '' } = useParams();
  const [searchParams, setSearchParams] = useSearchParams();
  const navigate = useNavigate();
  const qc = useQueryClient();

  const activeTab = searchParams.get('tab') || 'tickets';
  const setActiveTab = (tab: string) => {
    setSearchParams({ tab }, { replace: true });
  };

  const { data: me } = useQuery({ queryKey: ['me'], queryFn: api.me });
  const { data: projectsData } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const { data: detail, isLoading } = useQuery({
    queryKey: ['project', projectId],
    queryFn: () => api.getProject(projectId),
    enabled: !!projectId,
  });
  const { data: sysCfg } = useQuery({ queryKey: ['system-config'], queryFn: api.getSystemConfig });

  const isSuperAdmin = me?.user.role === 'super_admin';
  const projects = projectsData?.items ?? [];

  // Project tickets
  const [ticketQuery, setTicketQuery] = useState('');
  const [ticketStatus, setTicketStatus] = useState<string>('');
  const [newTicketOpen, setNewTicketOpen] = useState(false);
  const [newTicketForm] = Form.useForm<{ title: string; summary?: string; priority: string }>();

  const { data: ticketsData, isLoading: ticketsLoading } = useQuery({
    queryKey: ['project-tickets', projectId, ticketStatus, ticketQuery],
    queryFn: () =>
      api.listTickets({
        project_id: projectId,
        status: ticketStatus || undefined,
        q: ticketQuery.trim() || undefined,
      }),
    enabled: !!projectId,
  });

  const createTicketMut = useMutation({
    mutationFn: (vals: { title: string; summary?: string; priority: string }) => api.createTicket(projectId, vals),
    onSuccess: (created) => {
      message.success(`工单 ${created.number} 已创建`);
      setNewTicketOpen(false);
      newTicketForm.resetFields();
      qc.invalidateQueries({ queryKey: ['project-tickets', projectId] });
      qc.invalidateQueries({ queryKey: ['tickets'] });
      navigate(`/tickets/${created.id}`);
    },
    onError: (e: Error) => message.error(e.message),
  });

  // Profile & Agent config
  const [profileMD, setProfileMD] = useState('');
  const [cfgForm] = Form.useForm<ProjectAgentConfig>();

  useEffect(() => {
    if (detail?.project) {
      setProfileMD(detail.project.profile_md || '');
      cfgForm.setFieldsValue(detail.project.agent_config);
    }
  }, [detail, cfgForm]);

  const saveProfileMut = useMutation({
    mutationFn: () => api.updateProjectProfile(projectId, profileMD),
    onSuccess: () => {
      message.success('项目档案已保存');
      qc.invalidateQueries({ queryKey: ['project', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const saveCfgMut = useMutation({
    mutationFn: async () => {
      const vals = await cfgForm.validateFields();
      return api.updateAgentConfig(projectId, vals);
    },
    onSuccess: () => {
      message.success('项目配置已保存');
      qc.invalidateQueries({ queryKey: ['project', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  // Role memory
  const [memRole, setMemRole] = useState<AgentRole>('dispatcher');
  const [memContent, setMemContent] = useState('');
  const [memSummary, setMemSummary] = useState('');

  const { data: memData } = useQuery({
    queryKey: ['agent-memory', projectId, memRole],
    queryFn: () => api.getAgentMemory(projectId, memRole),
    enabled: !!projectId && activeTab === 'memory',
  });
  const { data: memChanges } = useQuery({
    queryKey: ['agent-memory-changes', projectId, memRole],
    queryFn: () => api.listMemoryChanges(projectId, memRole),
    enabled: !!projectId && activeTab === 'memory',
  });

  useEffect(() => {
    if (memData) setMemContent(memData.content);
  }, [memData]);

  const saveMemMut = useMutation({
    mutationFn: () => api.saveAgentMemory(projectId, memRole, memContent, memSummary || '更新角色记忆'),
    onSuccess: () => {
      message.success('角色记忆已保存');
      setMemSummary('');
      qc.invalidateQueries({ queryKey: ['agent-memory', projectId, memRole] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', projectId, memRole] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const rollbackMemMut = useMutation({
    mutationFn: (commit: string) => api.rollbackAgentMemory(projectId, memRole, commit),
    onSuccess: (res) => {
      message.success(`已回滚提交 ${res.rolled_back} → ${res.new_commit}`);
      qc.invalidateQueries({ queryKey: ['agent-memory', projectId, memRole] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', projectId, memRole] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const reflectMut = useMutation({
    mutationFn: () => api.triggerMemoryReflect(projectId, memRole),
    onSuccess: (res) => {
      message.success(res.message);
      qc.invalidateQueries({ queryKey: ['agent-memory', projectId, memRole] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', projectId, memRole] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const optionsForKind = (kind: ModelKind, includeVisionLLM = false, inheritLabel = '继承系统默认') => [
    { value: '', label: inheritLabel },
    ...Object.entries(sysCfg?.llm.model_profiles ?? {})
      .filter(([, v]) => {
        const k = (v.kind || 'llm') as ModelKind;
        return k === kind || (includeVisionLLM && k === 'llm' && (v.supports_vision ?? true));
      })
      .map(([k, v]) => ({ value: k, label: `${k} (${v.provider} / ${v.model})` })),
  ];

  if (isLoading) return <Card loading />;
  if (!detail?.project) {
    return (
      <Card>
        <Space direction="vertical">
          <Typography.Text>未找到该项目</Typography.Text>
          <Button onClick={() => navigate('/projects')}>返回项目列表</Button>
        </Space>
      </Card>
    );
  }

  const project = detail.project;

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Card size="small">
        <Row justify="space-between" align="middle" gutter={[12, 12]}>
          <Col>
            <Space wrap>
              <Button icon={<ArrowLeftOutlined />} onClick={() => navigate('/projects')}>
                全部项目
              </Button>
              <Select
                style={{ width: 260 }}
                value={project.id}
                onChange={(id) => navigate(`/projects/${id}?tab=${activeTab}`)}
                options={projects.map((p) => ({ value: p.id, label: `${p.key} · ${p.name}` }))}
              />
              {project.description && <Typography.Text type="secondary">{project.description}</Typography.Text>}
            </Space>
          </Col>
        </Row>
        <DingTalkCallback projectID={project.id} publicBaseURL={sysCfg?.server?.public_base_url} />
      </Card>

      <Card>
        <Tabs
          activeKey={activeTab}
          onChange={setActiveTab}
          items={[
            {
              key: 'tickets',
              label: '项目工单',
              children: (
                <Space direction="vertical" size={12} style={{ width: '100%' }}>
                  <Row justify="space-between" gutter={[12, 12]}>
                    <Col>
                      <Space wrap>
                        <Input.Search
                          allowClear
                          style={{ width: 260 }}
                          placeholder="搜索工单编号或标题"
                          value={ticketQuery}
                          onChange={(e) => setTicketQuery(e.target.value)}
                        />
                        <Select
                          allowClear
                          style={{ width: 160 }}
                          placeholder="筛选状态"
                          value={ticketStatus || undefined}
                          onChange={(v) => setTicketStatus(v ?? '')}
                          options={[
                            { value: 'investigating', label: '排查中' },
                            { value: 'waiting_info', label: '待补充' },
                            { value: 'waiting_tech_assist', label: '待技术协助' },
                            { value: 'confirmed_issue', label: '已确认缺陷' },
                            { value: 'answered', label: '已答复' },
                            { value: 'escalated', label: '已转人工' },
                            { value: 'human_handling', label: '人工处理中' },
                            { value: 'closed', label: '已关闭' },
                          ]}
                        />
                      </Space>
                    </Col>
                    <Col>
                      <Button type="primary" icon={<PlusOutlined />} onClick={() => setNewTicketOpen(true)}>
                        新建工单
                      </Button>
                    </Col>
                  </Row>

                  <Table<Ticket>
                    size="small"
                    rowKey="id"
                    loading={ticketsLoading}
                    dataSource={ticketsData?.items ?? []}
                    onRow={(record) => ({
                      onClick: () => navigate(`/tickets/${record.id}`),
                      style: { cursor: 'pointer' },
                    })}
                    columns={[
                      { title: '编号', dataIndex: 'number', width: 110, render: (v: string) => <Typography.Text strong>{v}</Typography.Text> },
                      { title: '标题', dataIndex: 'title' },
                      { title: '状态', dataIndex: 'status', width: 120, render: (s) => <TicketStatusTag status={s} /> },
                      { title: '模式', dataIndex: 'handling_mode', width: 100, render: (m) => <HandlingModeTag mode={m} /> },
                      { title: '类型', dataIndex: 'issue_kind', width: 100, render: (k) => <IssueKindTag kind={k} /> },
                      { title: '优先级', dataIndex: 'priority', width: 80, render: (v: string) => <Tag>{v}</Tag> },
                      { title: '上报人', dataIndex: 'reporter_name', width: 130, render: (v: string) => v || '-' },
                    ]}
                  />
                </Space>
              ),
            },
            {
              key: 'knowledge',
              label: '知识库',
              children: <ProjectKBPanel projectId={projectId} />,
            },
            {
              key: 'repos',
              label: '代码仓库',
              children: <ProjectReposPanel projectId={projectId} readonly={!isSuperAdmin} />,
            },
            {
              key: 'profile',
              label: '项目档案',
              children: (
                <Space direction="vertical" style={{ width: '100%' }} size={12}>
                  <Typography.Text type="secondary">
                    记录本项目的业务简介、模块划分、术语和部署说明，供排查与总结时参考。
                  </Typography.Text>
                  <CodeEditor
                    language="markdown"
                    minHeight={360}
                    value={profileMD}
                    readOnly={!isSuperAdmin}
                    onChange={setProfileMD}
                  />
                  {isSuperAdmin && (
                    <Button type="primary" icon={<SaveOutlined />} loading={saveProfileMut.isPending} onClick={() => saveProfileMut.mutate()}>
                      保存项目档案
                    </Button>
                  )}
                </Space>
              ),
            },
            {
              key: 'config',
              label: 'Agent 配置',
              children: (
                <Space direction="vertical" style={{ width: '100%' }} size={16}>
                  {isSuperAdmin && (
                    <Row justify="end">
                      <Button type="primary" icon={<SaveOutlined />} loading={saveCfgMut.isPending} onClick={() => saveCfgMut.mutate()}>
                        保存 Agent 配置
                      </Button>
                    </Row>
                  )}
                  <ConfigProvider componentDisabled={!isSuperAdmin}>
                    <Form form={cfgForm} layout="vertical">
                      <Tabs
                        size="small"
                        items={[
                          {
                            key: 'models',
                            label: '模型选择',
                            children: (
                              <Space direction="vertical" style={{ width: '100%' }} size={16}>
                                <Alert
                                  type="info"
                                  showIcon
                                  message={
                                    <span>
                                      模型供应商与档位统一在 <Link to="/system">系统设置 → 模型配置</Link> 维护，此处可按项目覆写。
                                    </span>
                                  }
                                />
                                <Row gutter={16}>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'default']} label="项目默认对话模型">
                                      <Select options={optionsForKind('llm')} />
                                    </Form.Item>
                                  </Col>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'dispatcher']} label="调度 Agent">
                                      <Select options={optionsForKind('llm')} />
                                    </Form.Item>
                                  </Col>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'ticket']} label="工单 Agent">
                                      <Select options={optionsForKind('llm')} />
                                    </Form.Item>
                                  </Col>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'curator']} label="总结 Agent">
                                      <Select options={optionsForKind('llm')} />
                                    </Form.Item>
                                  </Col>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'memory_reflect']} label="记忆反思">
                                      <Select options={optionsForKind('llm')} />
                                    </Form.Item>
                                  </Col>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'vision']} label="视觉理解">
                                      <Select options={optionsForKind('vision', true, '继承系统默认（默认使用主对话模型）')} />
                                    </Form.Item>
                                  </Col>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'ocr']} label="OCR 识别">
                                      <Select options={optionsForKind('ocr', false, '继承系统默认（默认使用内置 OCR）')} />
                                    </Form.Item>
                                  </Col>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'asr']} label="语音转写">
                                      <Select options={optionsForKind('asr', false, '继承系统默认')} />
                                    </Form.Item>
                                  </Col>
                                  <Col span={8}>
                                    <Form.Item name={['models', 'rerank']} label="检索重排">
                                      <Select options={optionsForKind('rerank', false, '继承系统默认')} />
                                    </Form.Item>
                                  </Col>
                                </Row>
                                <Card size="small" title="当前生效模型">
                                  <Space wrap>
                                    {Object.entries(detail.resolved_models ?? {}).map(([role, info]) => (
                                      <Tag key={role} color="geekblue">
                                        {role}: {info.profile_name} ({info.profile.model})
                                      </Tag>
                                    ))}
                                  </Space>
                                </Card>
                              </Space>
                            ),
                          },
                          {
                            key: 'dispatcher',
                            label: '调度与归属',
                            children: (
                              <Row gutter={16}>
                                <Col span={8}>
                                  <Form.Item name={['dispatcher', 'lookback_minutes']} label="@ 触发回溯时间窗 (分钟)">
                                    <InputNumber min={5} max={240} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['dispatcher', 'lookback_max_messages']} label="回溯最多消息数">
                                    <InputNumber min={10} max={200} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['dispatcher', 'quick_answer_min_score']} label="快速答复最低命中分">
                                    <InputNumber min={0.5} max={1} step={0.05} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['dispatcher', 'allow_quick_answer']} label="允许知识库快速答复" valuePropName="checked">
                                    <Switch />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['correlation', 'affinity_window_minutes']} label="同人消息归属窗 (分钟)">
                                    <InputNumber min={5} max={180} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['correlation', 'answer_window_minutes']} label="回答追问窗 (分钟)">
                                    <InputNumber min={15} max={720} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['correlation', 'file_lead_window_minutes']} label="文件邻近归属窗 (分钟)">
                                    <InputNumber min={1} max={60} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['correlation', 'auto_attach_min_score']} label="自动归入阈值">
                                    <InputNumber min={0.5} max={1} step={0.05} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={24}>
                                  <Form.Item name={['dispatcher', 'extra_prompt']} label="调度附加提示词">
                                    <CodeEditor minHeight={120} readOnly={!isSuperAdmin} placeholder="补充本项目的受理规范或话术要求..." />
                                  </Form.Item>
                                </Col>
                              </Row>
                            ),
                          },
                          {
                            key: 'ticket_lifecycle',
                            label: '工单与生命周期',
                            children: (
                              <Row gutter={16}>
                                <Col span={8}>
                                  <Form.Item name={['ticket_agent', 'max_steps_per_run']} label="单次运行最大步数">
                                    <InputNumber min={5} max={120} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['ticket_agent', 'max_tokens_per_run']} label="单次运行 Token 上限">
                                    <InputNumber min={50000} max={5000000} step={100000} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['ticket_agent', 'max_minutes_per_run']} label="单次运行最长时长 (分钟)">
                                    <InputNumber min={3} max={60} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['ticket_agent', 'max_tokens_per_ticket']} label="单工单累计 Token 上限">
                                    <InputNumber min={200000} max={20000000} step={200000} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['ticket_agent', 'max_concurrent']} label="最大并发活跃工单">
                                    <InputNumber min={1} max={20} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['lifecycle', 'max_investigation_minutes']} label="排查超时兜底 (分钟)">
                                    <InputNumber min={10} max={240} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={6}>
                                  <Form.Item name={['lifecycle', 'intake_ttl_minutes']} label="受理线索作废 (分钟)">
                                    <InputNumber min={15} max={720} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={6}>
                                  <Form.Item name={['lifecycle', 'followup_after_hours']} label="待补充提醒 (小时)">
                                    <InputNumber min={1} max={168} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={6}>
                                  <Form.Item name={['lifecycle', 'waiting_info_autoclose_hours']} label="待补充自动关闭 (小时)">
                                    <InputNumber min={12} max={720} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={6}>
                                  <Form.Item name={['lifecycle', 'answered_autoclose_days']} label="已答复自动关闭 (天)">
                                    <InputNumber min={1} max={30} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={24}>
                                  <Form.Item name={['ticket_agent', 'extra_prompt']} label="排查附加提示词">
                                    <CodeEditor minHeight={120} readOnly={!isSuperAdmin} placeholder="补充本项目的排查关注点、日志目录约定等..." />
                                  </Form.Item>
                                </Col>
                              </Row>
                            ),
                          },
                          {
                            key: 'curator_notify_sandbox',
                            label: '总结、沙箱与通知',
                            children: (
                              <Row gutter={16}>
                                <Col span={6}>
                                  <Form.Item name={['curator', 'enabled']} label="启用总结 Agent" valuePropName="checked">
                                    <Switch />
                                  </Form.Item>
                                </Col>
                                <Col span={6}>
                                  <Form.Item name={['curator', 'learn_from_auto_closed']} label="学习自动关闭工单" valuePropName="checked">
                                    <Switch />
                                  </Form.Item>
                                </Col>
                                <Col span={6}>
                                  <Form.Item name={['curator', 'nightly_cron']} label="知识整理定时 (Cron)">
                                    <Input placeholder="0 2 * * *" />
                                  </Form.Item>
                                </Col>
                                <Col span={6}>
                                  <Form.Item name={['memory', 'auto_reflect_enabled']} label="启用自动记忆反思" valuePropName="checked">
                                    <Switch />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['memory', 'reflect_cron']} label="记忆反思定时 (Cron)">
                                    <Input placeholder="0 3 * * *" />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['memory', 'max_chars_per_role']} label="单角色记忆字数上限">
                                    <InputNumber min={1000} max={20000} step={500} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['sandbox', 'image']} label="沙箱镜像（留空继承系统）">
                                    <Input placeholder="留空使用系统默认镜像" />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['notify_policy', 'tech_assist_timeout_minutes']} label="技术协助超时 (分钟)">
                                    <InputNumber min={5} max={480} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['notify_policy', 'tech_assist_on_timeout']} label="技术协助超时策略">
                                    <Select
                                      options={[
                                        { value: 'remind_only', label: '仅发送催办提醒（推荐）' },
                                        { value: 'escalate', label: '自动转人工处理' },
                                      ]}
                                    />
                                  </Form.Item>
                                </Col>
                                <Col span={8}>
                                  <Form.Item name={['notify_policy', 'dedupe_minutes']} label="通知去重窗口 (分钟)">
                                    <InputNumber min={1} max={120} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col span={12}>
                                  <Form.Item name={['notify_policy', 'escalation_webhook_url']} label="转人工通知 Webhook">
                                    <Input placeholder="https://oapi.dingtalk.com/robot/send?access_token=..." />
                                  </Form.Item>
                                </Col>
                                <Col span={12}>
                                  <Form.Item name={['notify_policy', 'tech_assist_webhook_url']} label="技术协助通知 Webhook">
                                    <Input placeholder="留空沿用转人工 Webhook" />
                                  </Form.Item>
                                </Col>
                                <Col span={12}>
                                  <Form.Item name={['notify_policy', 'issue_confirmed_webhook_url']} label="已确认缺陷通知 Webhook">
                                    <Input placeholder="留空沿用转人工 Webhook" />
                                  </Form.Item>
                                </Col>
                                <Col span={12}>
                                  <Form.Item name={['notify_policy', 'notify_emails']} label="通知邮箱（逗号分隔）">
                                    <Input placeholder="dev1@corp.com, lead@corp.com" />
                                  </Form.Item>
                                </Col>
                              </Row>
                            ),
                          },
                        ]}
                      />
                    </Form>
                  </ConfigProvider>
                </Space>
              ),
            },
            {
              key: 'memory',
              label: '角色记忆',
              children: (
                <Space direction="vertical" style={{ width: '100%' }} size={12}>
                  <Row justify="space-between" align="middle">
                    <Col>
                      <Space>
                        <Typography.Text strong>角色：</Typography.Text>
                        <Select<AgentRole>
                          value={memRole}
                          onChange={setMemRole}
                          style={{ width: 200 }}
                          options={(['dispatcher', 'ticket', 'curator'] as AgentRole[]).map((r) => ({
                            value: r,
                            label: ROLE_LABELS[r],
                          }))}
                        />
                      </Space>
                    </Col>
                    {isSuperAdmin && (
                      <Col>
                        <Button icon={<SyncOutlined />} loading={reflectMut.isPending} onClick={() => reflectMut.mutate()}>
                          立即反思更新
                        </Button>
                      </Col>
                    )}
                  </Row>

                  <CodeEditor
                    language="markdown"
                    minHeight={320}
                    value={memContent}
                    readOnly={!isSuperAdmin}
                    onChange={setMemContent}
                  />

                  {isSuperAdmin && (
                    <Row gutter={12}>
                      <Col flex="auto">
                        <Input
                          placeholder="修改说明"
                          value={memSummary}
                          onChange={(e) => setMemSummary(e.target.value)}
                        />
                      </Col>
                      <Col>
                        <Button type="primary" loading={saveMemMut.isPending} onClick={() => saveMemMut.mutate()}>
                          保存记忆
                        </Button>
                      </Col>
                    </Row>
                  )}

                  <Card size="small" title="变更历史">
                    <List
                      size="small"
                      dataSource={memChanges?.items ?? []}
                      renderItem={(c) => (
                        <List.Item
                          actions={
                            isSuperAdmin && c.git_commit
                              ? [
                                  <Popconfirm
                                    key="rb"
                                    title={`确定回滚提交 ${c.git_commit} 吗？`}
                                    onConfirm={() => rollbackMemMut.mutate(c.git_commit)}
                                  >
                                    <Button size="small" icon={<RollbackOutlined />}>
                                      回滚
                                    </Button>
                                  </Popconfirm>,
                                ]
                              : undefined
                          }
                        >
                          <Space>
                            <Tag>{c.git_commit || 'init'}</Tag>
                            <span>{c.summary}</span>
                            <Typography.Text type="secondary">{c.actor}</Typography.Text>
                          </Space>
                        </List.Item>
                      )}
                    />
                  </Card>
                </Space>
              ),
            },
          ]}
        />
      </Card>

      <Modal
        title={`新建工单 · ${project.name}`}
        open={newTicketOpen}
        okText="创建"
        confirmLoading={createTicketMut.isPending}
        onOk={() => newTicketForm.submit()}
        onCancel={() => {
          setNewTicketOpen(false);
          newTicketForm.resetFields();
        }}
      >
        <Form
          form={newTicketForm}
          layout="vertical"
          initialValues={{ priority: 'P3' }}
          onFinish={(vals) => createTicketMut.mutate(vals)}
        >
          <Form.Item name="title" label="标题" rules={[{ required: true, message: '请输入工单标题' }]}>
            <Input placeholder="简要描述遇到的问题" />
          </Form.Item>
          <Form.Item name="priority" label="优先级" rules={[{ required: true }]}>
            <Select
              options={[
                { value: 'P1', label: 'P1（紧急）' },
                { value: 'P2', label: 'P2（高）' },
                { value: 'P3', label: 'P3（中）' },
                { value: 'P4', label: 'P4（低）' },
              ]}
            />
          </Form.Item>
          <Form.Item name="summary" label="问题描述">
            <CodeEditor minHeight={140} placeholder="补充现象、复现步骤、报错信息等..." />
          </Form.Item>
        </Form>
      </Modal>
    </Space>
  );
}
