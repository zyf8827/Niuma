import {
  PlusOutlined,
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
  Modal,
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
import type { ReactNode } from 'react';
import { Link, Navigate, NavLink, useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { CodeEditor } from '../components/CodeEditor';
import { MemoryChangeHistory } from '../components/MemoryChangeHistory';
import { ProjectLifecycleSettings } from '../components/ProjectLifecycleSettings';
import { ProjectQARecords } from '../components/ProjectQARecords';
import { ProjectReposPanel } from '../components/ProjectReposPanel';
import { HandlingModeTag, IssueKindTag, PriorityTag, TicketSourceTag, TicketStatusTag, priorityLevels } from '../components/TicketBadges';
import { ProjectKBPanel } from '../components/kb/ProjectKBPanel';
import { ProjectIMAccounts } from '../components/ProjectIMAccounts';
import { ProjectRuntimePanel } from '../components/ProjectRuntimePanel';
import {
  blankTechAssistTargetSecrets,
  sanitizeTechAssistTargets,
  TechAssistTargetsField,
  type TechAssistTargetForm,
} from '../components/TechAssistTargetsField';
import {
  PROJECT_SETTINGS_SECTIONS,
  isProjectSection,
  isProjectSettingsSection,
  parseProjectSectionPath,
  projectSectionPath,
  type ProjectSection,
} from '../layouts/projectSections';
import type { AgentRole, ModelKind, ProjectAgentConfig, Ticket } from '../types/domain';

const ROLE_LABELS: Record<AgentRole, string> = {
  dispatcher: '调度 Agent',
  dws_correlation: 'DWS 消息关联 Agent',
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
  const { projectId = '', '*': rest = '' } = useParams();
  const [searchParams] = useSearchParams();
  const navigate = useNavigate();
  const qc = useQueryClient();

  // The URL names the section. A section stays mounted once visited, only hidden,
  // so unsaved edits survive switching the way they did under tabs.
  const section = parseProjectSectionPath(rest);
  const [visitedState, setVisitedState] = useState<{ projectId: string; sections: ProjectSection[] }>({
    projectId,
    sections: [],
  });
  const visited = visitedState.projectId === projectId ? visitedState.sections : section ? [section] : [];

  useEffect(() => {
    if (section && !visited.includes(section)) {
      setVisitedState({ projectId, sections: [...visited, section] });
    }
  }, [projectId, section, visited]);

  useEffect(() => {
    window.scrollTo({ top: 0 });
  }, [section]);

  const { data: me } = useQuery({ queryKey: ['me'], queryFn: api.me });
  const { data: detail, isLoading } = useQuery({
    queryKey: ['project', projectId],
    queryFn: () => api.getProject(projectId),
    enabled: !!projectId,
  });
  const { data: sysCfg } = useQuery({ queryKey: ['system-config'], queryFn: api.getSystemConfig });

  const isSuperAdmin = me?.user.role === 'super_admin';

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
  const [clearTicketWebhook, setClearTicketWebhook] = useState(false);
  const [clearTicketSignSecret, setClearTicketSignSecret] = useState(false);

  const savedProfile = detail?.project.profile_md;
  const savedAgentConfig = detail?.project.agent_config;
  useEffect(() => {
    setProfileMD(savedProfile || '');
  }, [projectId, savedProfile]);
  useEffect(() => {
    if (savedAgentConfig) {
      const cfg = savedAgentConfig;
      setClearTicketWebhook(false);
      setClearTicketSignSecret(false);
      const targets = (cfg.notify_policy as { tech_assist_targets?: TechAssistTargetForm[] }).tech_assist_targets;
      cfgForm.setFieldsValue({
        ...cfg,
        // Unset slots are omitted by the API (omitempty). '' selects the inherit option instead of a blank box.
        models: {
          default: cfg.models?.default ?? '',
          dispatcher: cfg.models?.dispatcher ?? '',
          dws_correlation: cfg.models?.dws_correlation ?? '',
          ticket: cfg.models?.ticket ?? '',
          curator: cfg.models?.curator ?? '',
          memory_reflect: cfg.models?.memory_reflect ?? '',
          kb_migrator: cfg.models?.kb_migrator ?? '',
          vision: cfg.models?.vision ?? '',
          ocr: cfg.models?.ocr ?? '',
          asr: cfg.models?.asr ?? '',
          rerank: cfg.models?.rerank ?? '',
        },
        notify_policy: {
          ...cfg.notify_policy,
          ticket_event_emails: cfg.notify_policy.ticket_event_emails ?? '',
          ticket_event_webhook_url: '',
          ticket_event_sign_secret: '',
          ticket_event_keyword: cfg.notify_policy.ticket_event_keyword ?? '',
          tech_assist_targets: Array.isArray(targets) ? blankTechAssistTargetSecrets(targets) : undefined,
        },
      });
    }
  }, [projectId, savedAgentConfig, cfgForm]);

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
      notify.ticket_event_webhook_url = clearTicketWebhook ? '' : notify.ticket_event_webhook_url?.trim() || undefined;
      notify.ticket_event_sign_secret = clearTicketWebhook || clearTicketSignSecret
        ? ''
        : notify.ticket_event_sign_secret?.trim() || undefined;
      if (Array.isArray(notify.tech_assist_targets)) {
        notify.tech_assist_targets = sanitizeTechAssistTargets(notify.tech_assist_targets);
      } else {
        delete notify.tech_assist_targets;
      }
      return api.updateAgentConfig(projectId, {
        ...detail?.project.agent_config,
        ...vals,
        models: { ...savedAgentConfig?.models, ...vals.models },
        notify_policy: notify,
      });
    },
    onSuccess: () => {
      cfgForm.setFieldValue(['notify_policy', 'ticket_event_webhook_url'], '');
      cfgForm.setFieldValue(['notify_policy', 'ticket_event_sign_secret'], '');
      setClearTicketWebhook(false);
      setClearTicketSignSecret(false);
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
    enabled: !!projectId && section === 'memory',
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

  // Links written before sections became path segments used ?tab=.
  const legacyTab = searchParams.get('tab');
  if (legacyTab && isProjectSection(legacyTab)) {
    return <Navigate to={projectSectionPath(projectId, legacyTab)} replace />;
  }
  if (!rest) return <Navigate to={projectSectionPath(projectId, 'tickets')} replace />;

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

  const pane = (key: ProjectSection, children: ReactNode) =>
    visited.includes(key) ? (
      <div key={`${projectId}:${key}`} hidden={key !== section}>
        {children}
      </div>
    ) : null;

  const settingsSection = isProjectSettingsSection(section) ? section : undefined;

  return (
    <>
      {pane('tickets', (
        <Card size="small" className="niuma-table-card niuma-table-card--with-toolbar" styles={{ body: { padding: 0 } }}>
          <div className="niuma-toolbar">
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
          {/* Column widths include the 16px cell padding of .niuma-table-card--with-toolbar. */}
          <Table<Ticket>
            size="small"
            rowKey="id"
            tableLayout="fixed"
            scroll={{ x: 832 }}
            loading={ticketsLoading}
            dataSource={ticketsData?.items ?? []}
            onRow={(record) => ({
              onClick: () => navigate(`/tickets/${record.id}`),
              style: { cursor: 'pointer' },
            })}
            columns={[
              { title: '编号', dataIndex: 'number', width: 116, ellipsis: true, render: (v: string) => <Typography.Text strong>{v}</Typography.Text> },
              { title: '标题', dataIndex: 'title', ellipsis: true },
              { title: '来源', render: (_, item) => <TicketSourceTag source={item.source} /> },
              { title: '状态', dataIndex: 'status', width: 126, render: (s) => <TicketStatusTag status={s} /> },
              { title: '模式', dataIndex: 'handling_mode', width: 108, render: (m) => <HandlingModeTag mode={m} /> },
              { title: '类型', dataIndex: 'issue_kind', width: 100, render: (k) => <IssueKindTag kind={k} /> },
              { title: '优先级', dataIndex: 'priority', width: 96, render: (v: string) => <PriorityTag priority={v} /> },
              { title: '上报人', dataIndex: 'reporter_name', width: 126, ellipsis: true, render: (v: string) => v || '-' },
            ]}
          />
        </Card>
      ))}

      {pane('qa', <ProjectQARecords key={projectId} projectId={projectId} active={section === 'qa'} />)}

      {/* Remounted on each visit so the topology replays its entrance and flow animations. */}
      {pane(
        'runtime',
        section === 'runtime' ? (
          <Card styles={{ body: { padding: '16px 20px 20px' } }}>
            <ProjectRuntimePanel projectId={projectId} />
          </Card>
        ) : null,
      )}

      {pane('knowledge', <ProjectKBPanel projectId={projectId} />)}

      {pane('repos', <ProjectReposPanel projectId={projectId} readonly={!isSuperAdmin} />)}

      {/* Settings sections share a persistent left menu, like the system settings page. The
          wrapper stays mounted on object sections (hidden) so visited panes keep unsaved
          edits, matching the pane() behavior above. */}
      <div hidden={settingsSection === undefined}>
        <div className={settingsSection ? 'niuma-settings-layout' : undefined}>
          {settingsSection && (
            <nav className="niuma-settings-menu" aria-label="项目设置">
              {PROJECT_SETTINGS_SECTIONS.map((item) => (
                <NavLink
                  key={item.key}
                  to={projectSectionPath(projectId, item.key)}
                  className={`niuma-settings-menu-item${item.key === settingsSection ? ' is-active' : ''}`}
                  aria-current={item.key === settingsSection ? 'page' : undefined}
                >
                  {item.label}
                </NavLink>
              ))}
            </nav>
          )}
          <div className="niuma-settings-body">
            {pane('im', (
              <Card title="IM 接入" styles={{ body: { padding: '18px 20px 20px' } }}>
                {isSuperAdmin ? <ProjectIMAccounts projectId={project.id} /> : (
                  <Typography.Text type="secondary">项目接入账号由系统管理员配置。</Typography.Text>
                )}
              </Card>
            ))}

      {pane('profile', (
        <Space direction="vertical" size="large" style={{ width: '100%' }}>
          <Card
            title="项目档案"
            extra={
              isSuperAdmin ? (
                <Button type="primary" icon={<SaveOutlined />} loading={saveProfileMut.isPending} onClick={() => saveProfileMut.mutate()}>
                  保存项目档案
                </Button>
              ) : undefined
            }
          >
            <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
              记录本项目的业务简介、模块划分、术语和部署说明，供排查与总结时参考。
            </Typography.Paragraph>
            <CodeEditor
              language="markdown"
              minHeight={360}
              value={profileMD}
              readOnly={!isSuperAdmin}
              onChange={setProfileMD}
            />
          </Card>
          {isSuperAdmin && <ProjectLifecycleSettings key={detail.project.id} project={detail.project} />}
        </Space>
      ))}

      {pane('config', (
        <Card
          title="Agent 设置"
          extra={
            isSuperAdmin ? (
              <Button type="primary" icon={<SaveOutlined />} loading={saveCfgMut.isPending} onClick={() => saveCfgMut.mutate()}>
                保存 Agent 设置
              </Button>
            ) : undefined
          }
        >
          <ConfigProvider componentDisabled={!isSuperAdmin}>
            <Form form={cfgForm} layout="vertical">
              <Alert
                type="info"
                showIcon
                style={{ marginBottom: 16 }}
                message={
                  <span>
                    下面按 Agent 分开。模型档位在 <Link to="/system">系统设置 → 模型配置</Link> 维护。上下文压缩和单次模型调用超时对调度、工单、知识库迁移共用；沙箱资源对工单和知识库迁移共用，均在{' '}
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
              <Row gutter={16}>
                <AgentSectionTitle title="工单通知" hint="Web 或 IM 建单、Agent 申请转人工时发送。邮件和钉钉群机器人可以同时配置。" />
                <Col xs={24} md={12}>
                  <Form.Item name={['notify_policy', 'ticket_event_emails']} label="通知收件人"
                    extra="使用系统 SMTP。多个邮箱用逗号分隔，留空停发。">
                    <Input placeholder="support@corp.com, lead@corp.com" />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item name={['notify_policy', 'ticket_event_webhook_url']} label="钉钉群机器人 Webhook"
                    extra={savedAgentConfig?.notify_policy.has_ticket_event_webhook ? '已配置，留空保留。' : '在钉钉群添加自定义机器人后填写。'}>
                    <Input.Password autoComplete="new-password" disabled={clearTicketWebhook} />
                  </Form.Item>
                  {savedAgentConfig?.notify_policy.has_ticket_event_webhook && (
                    <Form.Item label="移除钉钉群机器人">
                      <Switch aria-label="移除钉钉群机器人" checked={clearTicketWebhook} onChange={setClearTicketWebhook} />
                    </Form.Item>
                  )}
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item name={['notify_policy', 'ticket_event_keyword']} label="钉钉安全关键字"
                    extra="机器人启用自定义关键字校验时填写。">
                    <Input maxLength={128} disabled={clearTicketWebhook} />
                  </Form.Item>
                </Col>
                <Col xs={24} md={12}>
                  <Form.Item name={['notify_policy', 'ticket_event_sign_secret']} label="钉钉加签密钥"
                    extra={savedAgentConfig?.notify_policy.has_ticket_event_sign_secret ? '已配置，留空保留。' : '机器人启用加签时填写。'}>
                    <Input.Password autoComplete="new-password" disabled={clearTicketWebhook || clearTicketSignSecret} />
                  </Form.Item>
                  {savedAgentConfig?.notify_policy.has_ticket_event_sign_secret && (
                    <Form.Item label="清除钉钉加签密钥">
                      <Switch aria-label="清除钉钉加签密钥" checked={clearTicketSignSecret} disabled={clearTicketWebhook} onChange={setClearTicketSignSecret} />
                    </Form.Item>
                  )}
                </Col>
              </Row>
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
                        <AgentSectionTitle title="调度上下文回溯" hint="主动 @ 机器人或私聊时读取近期消息，默认回看 60 分钟、最多 200 条。" />
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['dispatcher', 'lookback_minutes']} label="回溯时间窗 (分钟)">
                            <InputNumber min={5} max={1440} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['dispatcher', 'lookback_max_messages']} label="回溯最多消息数">
                            <InputNumber min={10} max={500} style={{ width: '100%' }} />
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
                    key: 'dws_correlation',
                    label: 'DWS 消息关联',
                    children: (
                      <Row gutter={16}>
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'dws_correlation']} label="模型档位" extra="用于启用 DWS 的钉钉群。关联候选窗口为工单 4 小时、问答 1 小时。">
                            <Select options={optionsForKind('llm', false, '继承项目默认')} />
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
                        <AgentSectionTitle title="角色记忆" hint="打开后按下面的 Cron 更新调度、问答、工单和总结角色的 Learned 区块。" />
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
                          <Form.Item name={['memory', 'reflect_cron']} label="记忆反思定时 (Cron)" extra="五段式，按服务器时区，留空为 0 3 * * *；可用 TZ=Asia/Shanghai 前缀指定时区">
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
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'kb_migrator']} label="模型档位" extra="留空时沿用总结 Agent 的档位。">
                            <Select options={optionsForKind('llm', false, '沿用总结 Agent')} />
                          </Form.Item>
                        </Col>
                        <AgentSectionTitle
                          title="导入运行预算"
                          hint="上传知识库压缩包时使用。解压体积和文件数在系统设置 → 接入与通知。"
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
        </Card>
      ))}

      {pane('memory', (
        <Card
          title="角色记忆"
          extra={
            isSuperAdmin ? (
              <Button icon={<SyncOutlined />} loading={reflectMut.isPending} onClick={() => reflectMut.mutate()}>
                立即反思更新
              </Button>
            ) : undefined
          }
        >
          <Space direction="vertical" style={{ width: '100%' }} size={12}>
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

            <MemoryChangeHistory
              projectId={project.id}
              role={memRole}
              canRollback={isSuperAdmin}
              rollingBackCommit={rollbackMemMut.isPending ? rollbackMemMut.variables : undefined}
              onRollback={(commit) => rollbackMemMut.mutate(commit)}
            />
          </Space>
        </Card>
      ))}
          </div>
        </div>
      </div>

      {section === null && (
        <Card>
          <Space direction="vertical">
            <Typography.Text>项目里没有这个分区</Typography.Text>
            <Button onClick={() => navigate(projectSectionPath(projectId, 'tickets'))}>返回项目工单</Button>
          </Space>
        </Card>
      )}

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
    </>
  );
}
