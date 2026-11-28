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
import { ProjectQARecords } from '../components/ProjectQARecords';
import { ProjectReposPanel } from '../components/ProjectReposPanel';
import { HandlingModeTag, IssueKindTag, PriorityTag, TicketStatusTag, priorityLevels } from '../components/TicketBadges';
import { ProjectKBPanel } from '../components/kb/ProjectKBPanel';
import { ProjectDingTalkGroupsCard } from '../components/ProjectDingTalkGroupsCard';
import { ProjectRuntimePanel } from '../components/ProjectRuntimePanel';
import {
  blankTechAssistTargetSecrets,
  sanitizeTechAssistTargets,
  TechAssistTargetsField,
  type TechAssistTargetForm,
} from '../components/TechAssistTargetsField';
import type { AgentRole, ModelKind, ProjectAgentConfig, Ticket } from '../types/domain';

const ROLE_LABELS: Record<AgentRole, string> = {
  dispatcher: '调度 Agent',
  ticket: '工单 Agent',
  curator: '总结 Agent',
  memory_reflect: '记忆反思',
  kb_migrator: '知识库导入',
  qa: '问答 Agent',
};

function AgentSectionTitle({ title, hint }: { title: string; hint?: string }) {
  return (
    <Col span={24}>
      <Typography.Title level={5} style={{ marginTop: 4, marginBottom: hint ? 0 : 12 }}>
        {title}
      </Typography.Title>
      {hint ? (
        <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
          {hint}
        </Typography.Paragraph>
      ) : null}
    </Col>
  );
}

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
      const cfg = detail.project.agent_config;
      const targets = (cfg.notify_policy as { tech_assist_targets?: TechAssistTargetForm[] }).tech_assist_targets;
      cfgForm.setFieldsValue({
        ...cfg,
        notify_policy: {
          ...cfg.notify_policy,
          tech_assist_targets: Array.isArray(targets) ? blankTechAssistTargetSecrets(targets) : undefined,
        },
      });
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
      const notify = {
        ...detail?.project.agent_config.notify_policy,
        ...vals.notify_policy,
      } as ProjectAgentConfig['notify_policy'] & { tech_assist_targets?: TechAssistTargetForm[] };
      if (Array.isArray(notify.tech_assist_targets)) {
        notify.tech_assist_targets = sanitizeTechAssistTargets(notify.tech_assist_targets);
      } else {
        delete notify.tech_assist_targets;
      }
      return api.updateAgentConfig(projectId, {
        ...detail?.project.agent_config,
        ...vals,
        notify_policy: notify,
      });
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
          <Col flex="auto">
            <Space wrap size={10} style={{ width: '100%' }}>
              <Button icon={<ArrowLeftOutlined />} onClick={() => navigate('/projects')}>
                全部项目
              </Button>
              <Select
                style={{ minWidth: 200, maxWidth: 320 }}
                value={project.id}
                onChange={(id) => navigate(`/projects/${id}?tab=${activeTab}`)}
                options={projects.map((p) => ({ value: p.id, label: `${p.key} · ${p.name}` }))}
              />
              {project.description && <Typography.Text type="secondary">{project.description}</Typography.Text>}
            </Space>
          </Col>
          <Col>
            <Space size={6}>
              <Tag color={project.agent_config.dingtalk_bot?.enabled ? 'blue' : 'default'}>
                {project.agent_config.dingtalk_bot?.enabled
                  ? `钉钉机器人 (${project.agent_config.dingtalk_bot.mode === 'stream' ? 'Stream' : 'HTTP'})`
                  : '钉钉接入: 系统默认/未配置'}
              </Tag>
              <Button size="small" onClick={() => setActiveTab('dingtalk')}>
                配置钉钉
              </Button>
            </Space>
          </Col>
        </Row>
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
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                    <Space wrap style={{ flex: '1 1 280px' }}>
                      <Input.Search
                        allowClear
                        style={{ width: '100%', maxWidth: 240 }}
                        placeholder="搜索工单编号或标题"
                        value={ticketQuery}
                        onChange={(e) => setTicketQuery(e.target.value)}
                      />
                      <Select
                        allowClear
                        style={{ width: 150 }}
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
                    <Button type="primary" icon={<PlusOutlined />} onClick={() => setNewTicketOpen(true)}>
                      新建工单
                    </Button>
                  </div>

                  <Table<Ticket>
                    size="small"
                    rowKey="id"
                    tableLayout="fixed"
                    scroll={{ x: 720 }}
                    loading={ticketsLoading}
                    dataSource={ticketsData?.items ?? []}
                    onRow={(record) => ({
                      onClick: () => navigate(`/tickets/${record.id}`),
                      style: { cursor: 'pointer' },
                    })}
                    columns={[
                      { title: '编号', dataIndex: 'number', width: 100, ellipsis: true, render: (v: string) => <Typography.Text strong>{v}</Typography.Text> },
                      { title: '标题', dataIndex: 'title', ellipsis: true },
                      { title: '状态', dataIndex: 'status', width: 110, render: (s) => <TicketStatusTag status={s} /> },
                      { title: '模式', dataIndex: 'handling_mode', width: 92, render: (m) => <HandlingModeTag mode={m} /> },
                      { title: '类型', dataIndex: 'issue_kind', width: 84, render: (k) => <IssueKindTag kind={k} /> },
                      { title: '优先级', dataIndex: 'priority', width: 80, render: (v: string) => <PriorityTag priority={v} /> },
                      { title: '上报人', dataIndex: 'reporter_name', width: 110, ellipsis: true, render: (v: string) => v || '-' },
                    ]}
                  />
                </Space>
              ),
            },
            {
              key: 'qa',
              label: '问答记录',
              children: <ProjectQARecords key={projectId} projectId={projectId} active={activeTab === 'qa'} />,
            },
            {
              key: 'runtime',
              label: '运行状态',
              children: <ProjectRuntimePanel projectId={projectId} />,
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
              key: 'dingtalk',
              label: '钉钉接入',
              children: (() => {
                const origin = (sysCfg?.server?.public_base_url || sysCfg?.server?.default_public_base_url || '')
                  .trim()
                  .replace(/\/$/, '');
                return (
                  <ProjectDingTalkGroupsCard
                    project={project}
                    canEdit={isSuperAdmin}
                    callbackURL={origin ? `${origin}/api/v1/webhooks/dingtalk/${project.id}` : ''}
                    usingDefaultOrigin={!sysCfg?.server?.public_base_url && Boolean(sysCfg?.server?.default_public_base_url)}
                  />
                );
              })(),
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
              label: 'Agent 设置',
              children: (
                <Space direction="vertical" style={{ width: '100%' }} size={16}>
                  {isSuperAdmin && (
                    <Row justify="end">
                      <Button type="primary" icon={<SaveOutlined />} loading={saveCfgMut.isPending} onClick={() => saveCfgMut.mutate()}>
                        保存 Agent 设置
                      </Button>
                    </Row>
                  )}
                  <ConfigProvider componentDisabled={!isSuperAdmin}>
                    <Form form={cfgForm} layout="vertical">
                      <Alert
                        type="info"
                        showIcon
                        style={{ marginBottom: 16 }}
                        message={
                          <span>
                            下面按 Agent 分开。模型档位在 <Link to="/system">系统设置 → 模型配置</Link> 维护。沙箱资源、上下文压缩和单次模型调用超时对调度、工单、知识库迁移共用，在{' '}
                            <Link to="/system">系统设置 → 执行与运行</Link>。
                          </span>
                        }
                      />
                      <Row gutter={16}>
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'default']} label="项目默认对话模型（各 Agent 未单独指定时使用）">
                            <Select options={optionsForKind('llm')} />
                          </Form.Item>
                        </Col>
                      </Row>
                      <Card size="small" title="当前生效模型" style={{ marginBottom: 16 }}>
                        <Space wrap>
                          {Object.entries(detail.resolved_models ?? {}).map(([role, info]) => (
                            <Tag key={role} color="geekblue">
                              {role}: {info.profile_name} ({info.profile.model})
                            </Tag>
                          ))}
                        </Space>
                      </Card>
                      <Tabs
                        size="small"
                        destroyInactiveTabPane={false}
                        items={[
                          {
                            key: 'dispatcher',
                            label: '调度 Agent',
                            children: (
                              <Row gutter={16}>
                                <Col xs={24} md={12}>
                                  <Form.Item name={['models', 'dispatcher']} label="模型档位">
                                    <Select options={optionsForKind('llm', false, '继承项目默认')} />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle title="回溯与合并" hint="同一会话里连续发言会合成一轮再调用模型。合并等待填 0 则立即运行。" />
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['dispatcher', 'lookback_minutes']} label="@ 触发回溯时间窗 (分钟)">
                                    <InputNumber min={5} max={1440} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['dispatcher', 'lookback_max_messages']} label="回溯最多消息数">
                                    <InputNumber min={10} max={500} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['dispatcher', 'debounce_seconds']} label="合并等待 (秒，0 为立即)">
                                    <InputNumber min={0} max={120} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['dispatcher', 'debounce_max_seconds']} label="连续发言最长等待 (秒)">
                                    <InputNumber min={0} max={300} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle title="单次运行预算" />
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['dispatcher', 'max_steps_per_run']} label="单次最大步数">
                                    <InputNumber min={4} max={40} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['dispatcher', 'max_seconds_per_run']} label="单次最长时长 (秒)">
                                    <InputNumber min={30} max={600} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['dispatcher', 'max_tokens_per_run']} label="单次 Token 上限">
                                    <InputNumber min={8000} max={1000000} step={10000} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle title="消息归属" hint="决定未 @ 的后续消息是归入已有工单，还是留给模型判断。" />
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['correlation', 'affinity_window_minutes']} label="同人消息归属窗 (分钟)">
                                    <InputNumber min={5} max={180} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['correlation', 'answer_window_minutes']} label="回答追问窗 (分钟)">
                                    <InputNumber min={15} max={720} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['correlation', 'auto_attach_min_score']} label="自动归入阈值">
                                    <InputNumber min={0.5} max={1} step={0.05} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['correlation', 'file_lead_window_minutes']} label="文件邻近归属窗 (分钟)" extra="尚未实现，保存后不会改变归属">
                                    <InputNumber min={1} max={60} style={{ width: '100%' }} />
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
                            key: 'ticket',
                            label: '工单 Agent',
                            children: (
                              <Row gutter={16}>
                                <Col xs={24} md={12}>
                                  <Form.Item name={['models', 'ticket']} label="模型档位">
                                    <Select options={optionsForKind('llm', false, '继承项目默认')} />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle title="附件理解" hint="排查附件时使用。未指定则走系统默认。" />
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['models', 'vision']} label="视觉理解">
                                    <Select options={optionsForKind('vision', true, '继承系统默认（默认使用主对话模型）')} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['models', 'ocr']} label="OCR 识别">
                                    <Select options={optionsForKind('ocr', false, '继承系统默认（默认使用内置 OCR）')} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['models', 'asr']} label="语音转写">
                                    <Select options={optionsForKind('asr', false, '继承系统默认')} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['models', 'rerank']} label="检索重排">
                                    <Select options={optionsForKind('rerank', false, '继承系统默认')} />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle
                                  title="运行预算"
                                  hint="单次时长就是这一轮的截止时间。累计 token 用尽后不再开始新一轮，工单保持排查中。并发是本项目同时跑的工单数；全站上限在系统设置的「最大并发工单 Agent」。"
                                />
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['ticket_agent', 'max_steps_per_run']} label="单次运行最大步数">
                                    <InputNumber min={5} max={120} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['ticket_agent', 'max_tokens_per_run']} label="单次运行 Token 上限">
                                    <InputNumber min={50000} max={5000000} step={100000} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['ticket_agent', 'max_minutes_per_run']} label="单次运行最长时长 (分钟)">
                                    <InputNumber min={3} max={60} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['ticket_agent', 'max_tokens_per_ticket']} label="单工单累计 Token 上限">
                                    <InputNumber min={200000} max={20000000} step={200000} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['ticket_agent', 'max_concurrent']} label="本项目最大并发">
                                    <InputNumber min={1} max={20} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['sandbox', 'image']} label="沙箱镜像（留空继承系统）">
                                    <Input placeholder="留空使用系统默认镜像" />
                                  </Form.Item>
                                </Col>
                                <Col span={24}>
                                  <Form.Item name={['ticket_agent', 'extra_prompt']} label="排查附加提示词">
                                    <CodeEditor minHeight={120} readOnly={!isSuperAdmin} placeholder="补充本项目的排查关注点、日志目录约定等..." />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle title="工单生命周期" hint="只有两条自动关闭会执行。其余三项尚未接入。" />
                                <Col xs={24} sm={12} lg={6}>
                                  <Form.Item name={['lifecycle', 'waiting_info_autoclose_hours']} label="待补充自动关闭 (小时)">
                                    <InputNumber min={12} max={720} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} lg={6}>
                                  <Form.Item name={['lifecycle', 'answered_autoclose_days']} label="已答复自动关闭 (天)">
                                    <InputNumber min={1} max={30} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} lg={6}>
                                  <Form.Item name={['lifecycle', 'intake_ttl_minutes']} label="受理线索作废 (分钟)" extra="尚未实现">
                                    <InputNumber min={15} max={720} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} lg={6}>
                                  <Form.Item name={['lifecycle', 'followup_after_hours']} label="待补充提醒 (小时)" extra="尚未实现">
                                    <InputNumber min={1} max={168} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} lg={6}>
                                  <Form.Item name={['lifecycle', 'max_investigation_minutes']} label="排查超时兜底 (分钟)" extra="尚未实现">
                                    <InputNumber min={10} max={240} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle title="通知" hint="工单 Agent 请求技术协助、转人工或确认缺陷时使用。去重窗口实际读系统设置，不读这里。" />
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['notify_policy', 'tech_assist_timeout_minutes']} label="技术协助超时 (分钟)">
                                    <InputNumber min={5} max={480} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['notify_policy', 'tech_assist_on_timeout']} label="技术协助超时策略">
                                    <Select
                                      options={[
                                        { value: 'remind_only', label: '仅发送催办提醒（推荐）' },
                                        { value: 'escalate', label: '自动转人工处理' },
                                      ]}
                                    />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['notify_policy', 'dedupe_minutes']} label="通知去重窗口 (分钟)" extra="尚未使用，实际以系统设置为准">
                                    <InputNumber min={1} max={120} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} md={12}>
                                  <Form.Item name={['notify_policy', 'escalation_webhook_url']} label="转人工通知 Webhook">
                                    <Input placeholder="https://oapi.dingtalk.com/robot/send?access_token=..." />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} md={12}>
                                  <Form.Item name={['notify_policy', 'tech_assist_webhook_url']} label="技术协助通知 Webhook">
                                    <Input placeholder="留空沿用转人工 Webhook" />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} md={12}>
                                  <Form.Item name={['notify_policy', 'issue_confirmed_webhook_url']} label="已确认缺陷通知 Webhook">
                                    <Input placeholder="留空沿用转人工 Webhook" />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} md={12}>
                                  <Form.Item name={['notify_policy', 'notify_emails']} label="通知邮箱（逗号分隔）">
                                    <Input placeholder="dev1@corp.com, lead@corp.com" />
                                  </Form.Item>
                                </Col>
                                <TechAssistTargetsField />
                              </Row>
                            ),
                          },
                          {
                            key: 'curator',
                            label: '总结 Agent',
                            children: (
                              <Row gutter={16}>
                                <Col xs={24} md={12}>
                                  <Form.Item name={['models', 'curator']} label="模型档位">
                                    <Select options={optionsForKind('llm', false, '继承项目默认')} />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle title="关闭工单后的知识提炼" hint="工单关闭后立即提炼。定时 Cron 还没接入。" />
                                <Col xs={24} sm={12} lg={6}>
                                  <Form.Item name={['curator', 'enabled']} label="启用总结" valuePropName="checked">
                                    <Switch />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} lg={6}>
                                  <Form.Item name={['curator', 'learn_from_auto_closed']} label="学习自动关闭的工单" valuePropName="checked">
                                    <Switch />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['curator', 'nightly_cron']} label="知识整理定时 (Cron)" extra="尚未按此 Cron 执行">
                                    <Input placeholder="0 2 * * *" />
                                  </Form.Item>
                                </Col>
                              </Row>
                            ),
                          },
                          {
                            key: 'memory',
                            label: '记忆反思',
                            children: (
                              <Row gutter={16}>
                                <Col xs={24} md={12}>
                                  <Form.Item name={['models', 'memory_reflect']} label="模型档位">
                                    <Select options={optionsForKind('llm', false, '继承项目默认')} />
                                  </Form.Item>
                                </Col>
                                <AgentSectionTitle title="角色记忆" hint="打开后每 24 小时更新调度、问答、工单和总结角色的 Learned 区块。不读取下面的 Cron。" />
                                <Col xs={24} sm={12} lg={6}>
                                  <Form.Item name={['memory', 'auto_reflect_enabled']} label="启用自动记忆反思" valuePropName="checked">
                                    <Switch />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['memory', 'max_chars_per_role']} label="单角色记忆字数上限">
                                    <InputNumber min={1000} max={20000} step={500} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['memory', 'reflect_cron']} label="记忆反思定时 (Cron)" extra="尚未使用，当前固定每 24 小时">
                                    <Input placeholder="0 3 * * *" />
                                  </Form.Item>
                                </Col>
                              </Row>
                            ),
                          },
                          {
                            key: 'kb_migrator',
                            label: '知识库迁移',
                            children: (
                              <Row gutter={16}>
                                <AgentSectionTitle
                                  title="导入运行预算"
                                  hint="上传知识库压缩包时使用，模型档位跟总结 Agent。解压体积和文件数在系统设置 → 接入与通知。"
                                />
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['kb_migrator', 'max_steps_per_run']} label="单次最大步数">
                                    <InputNumber min={10} max={200} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['kb_migrator', 'max_tokens_per_run']} label="单次 Token 上限">
                                    <InputNumber min={100000} max={5000000} step={100000} style={{ width: '100%' }} />
                                  </Form.Item>
                                </Col>
                                <Col xs={24} sm={12} md={8}>
                                  <Form.Item name={['kb_migrator', 'max_minutes_per_run']} label="单次最长时长 (分钟)">
                                    <InputNumber min={5} max={120} style={{ width: '100%' }} />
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
                          options={(['dispatcher', 'qa', 'ticket', 'curator'] as AgentRole[]).map((r) => ({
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
              options={priorityLevels.map((item) => ({
                value: item.value,
                label: `${item.value} ${item.name}：${item.rule}`,
              }))}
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
