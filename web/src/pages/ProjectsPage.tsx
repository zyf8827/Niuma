import { InboxOutlined, RollbackOutlined, SaveOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Col,
  Collapse,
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
  Tabs,
  Tag,
  Typography,
  Upload,
  message,
} from 'antd';
import type { UploadFile } from 'antd';
import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { api } from '../api/client';
import type { AgentRole, KBImportJob, KBImportStatus, NewUserInput, ProjectAgentConfig } from '../types/domain';

const ROLE_LABELS: Record<AgentRole, string> = {
  dispatcher: '调度 Agent (Dispatcher)',
  ticket: '工单 Agent (Ticket)',
  curator: '总结 Agent (Curator)',
  memory_reflect: '记忆反思任务 (Reflection)',
  kb_migrator: '知识库迁移 Agent (KB Migrator)',
};

const IMPORT_STATUS_TAG: Record<KBImportStatus, { color: string; label: string }> = {
  queued: { color: 'default', label: '排队中' },
  running: { color: 'processing', label: '迁移智能体运行中' },
  completed: { color: 'success', label: '迁移完成' },
  failed: { color: 'error', label: '迁移失败' },
};

export function ProjectsPage() {
  const qc = useQueryClient();
  const { data: me } = useQuery({ queryKey: ['me'], queryFn: api.me });
  const { data: listData } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const { data: sysCfg } = useQuery({ queryKey: ['system-config'], queryFn: api.getSystemConfig });

  const projects = listData?.items ?? [];
  const [selectedId, setSelectedId] = useState<string>('');
  const activeId = selectedId || projects[0]?.id || '';

  const isSuperAdmin = me?.user.role === 'super_admin';
  const canEditProject = isSuperAdmin || me?.user.role === 'project_admin';
  const { data: users } = useQuery({ queryKey: ['users'], queryFn: api.listUsers, enabled: isSuperAdmin });
  const { data: members } = useQuery({
    queryKey: ['project-members', activeId],
    queryFn: () => api.listProjectMembers(activeId),
    enabled: isSuperAdmin && !!activeId,
  });
  const memberMut = useMutation({
    mutationFn: ({ projectId, userId, member }: { projectId: string; userId: string; member: boolean }) =>
      api.setProjectMember(projectId, userId, member),
    onSuccess: (_, { projectId }) => qc.invalidateQueries({ queryKey: ['project-members', projectId] }),
    onError: (e: Error) => message.error(e.message),
  });

  const [newUserOpen, setNewUserOpen] = useState(false);
  const [newUserForm] = Form.useForm<NewUserInput>();
  const createUserMut = useMutation({
    mutationFn: api.createUser,
    gcTime: 0,
    onSuccess: () => {
      setNewUserOpen(false);
      newUserForm.resetFields();
      qc.invalidateQueries({ queryKey: ['users'] });
      message.success('账号已创建，可在项目成员列表中授权');
      createUserMut.reset();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const { data: detail } = useQuery({
    queryKey: ['project', activeId],
    queryFn: () => api.getProject(activeId),
    enabled: !!activeId,
  });

  const [memRole, setMemRole] = useState<AgentRole>('dispatcher');
  const { data: memData } = useQuery({
    queryKey: ['agent-memory', activeId, memRole],
    queryFn: () => api.getAgentMemory(activeId, memRole),
    enabled: !!activeId,
  });
  const { data: memChanges } = useQuery({
    queryKey: ['agent-memory-changes', activeId, memRole],
    queryFn: () => api.listMemoryChanges(activeId, memRole),
    enabled: !!activeId,
  });

  const [profileMD, setProfileMD] = useState('');
  const [memContent, setMemContent] = useState('');
  const [memSummary, setMemSummary] = useState('');
  const [importFileList, setImportFileList] = useState<UploadFile[]>([]);
  const [importInstructions, setImportInstructions] = useState('');
  const [traceRunId, setTraceRunId] = useState('');
  const [cfgForm] = Form.useForm<ProjectAgentConfig>();

  const { data: kbImportsData } = useQuery({
    queryKey: ['kb-imports', activeId],
    queryFn: () => api.listKBImports(activeId),
    enabled: !!activeId,
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? [];
      return items.some((j) => j.status === 'queued' || j.status === 'running') ? 2500 : false;
    },
  });

  const { data: traceEventsData } = useQuery({
    queryKey: ['agent-events', traceRunId],
    queryFn: () => api.listAgentEvents(traceRunId),
    enabled: !!traceRunId,
    refetchInterval: () => {
      const activeJob = (kbImportsData?.items ?? []).find((j) => j.run_id === traceRunId);
      return activeJob && (activeJob.status === 'queued' || activeJob.status === 'running') ? 2500 : false;
    },
  });

  useEffect(() => {
    if (memData) setMemContent(memData.content);
  }, [memData]);

  useEffect(() => {
    if (detail?.project) {
      setProfileMD(detail.project.profile_md || '');
      cfgForm.setFieldsValue(detail.project.agent_config);
    }
  }, [detail, cfgForm]);

  const saveProfileMut = useMutation({
    mutationFn: () => api.updateProjectProfile(activeId, profileMD),
    onSuccess: () => {
      message.success('Project 档案已保存');
      qc.invalidateQueries({ queryKey: ['project', activeId] });
    },
  });

  const saveCfgMut = useMutation({
    mutationFn: async () => {
      const vals = await cfgForm.validateFields();
      return api.updateAgentConfig(activeId, vals);
    },
    onSuccess: () => {
      message.success('Project 全量 Agent 配置已保存');
      qc.invalidateQueries({ queryKey: ['project', activeId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const saveMemMut = useMutation({
    mutationFn: () => api.saveAgentMemory(activeId, memRole, memContent, memSummary || 'Web 人工编辑私有记忆'),
    onSuccess: () => {
      message.success('Agent 私有记忆已保存并提交 Git');
      setMemSummary('');
      qc.invalidateQueries({ queryKey: ['agent-memory', activeId, memRole] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', activeId, memRole] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const rollbackMemMut = useMutation({
    mutationFn: (commit: string) => api.rollbackAgentMemory(activeId, memRole, commit),
    onSuccess: (res) => {
      message.success(`已回滚提交 ${res.rolled_back} → ${res.new_commit}`);
      qc.invalidateQueries({ queryKey: ['agent-memory', activeId, memRole] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', activeId, memRole] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const reflectMut = useMutation({
    mutationFn: ({ projectId, role }: { projectId: string; role: AgentRole }) =>
      api.triggerMemoryReflect(projectId, role),
    onSuccess: (res, { projectId, role }) => {
      message.success(res.message);
      qc.invalidateQueries({ queryKey: ['agent-memory', projectId, role] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', projectId, role] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const importKBMut = useMutation({
    mutationFn: () => {
      const f = importFileList[0]?.originFileObj as File | undefined;
      if (!f) {
        return Promise.reject(new Error('请先选择要导入的 .zip 知识库压缩包'));
      }
      return api.kbImportZip(activeId, f, importInstructions);
    },
    onSuccess: (job: KBImportJob) => {
      message.success(`知识库迁移任务已启动 (${job.id})，迁移智能体正在阅读并重构 ${job.source_files?.length ?? 0} 个源文件`);
      setImportFileList([]);
      setImportInstructions('');
      qc.invalidateQueries({ queryKey: ['kb-imports', activeId] });
      qc.invalidateQueries({ queryKey: ['kb-tree', activeId] });
      qc.invalidateQueries({ queryKey: ['kb-history', activeId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const profileOptions = [
    { value: '', label: '继承默认（Project / 系统默认）' },
    ...Object.entries(sysCfg?.llm.model_profiles ?? {}).map(([k, v]) => ({
      value: k,
      label: `${k} (${v.provider} / ${v.model})`,
    })),
  ];

  return (
    <Row gutter={16}>
      <Col span={6}>
        <Card title="Project 列表">
          <List
            dataSource={projects}
            renderItem={(p) => (
              <List.Item
                onClick={() => setSelectedId(p.id)}
                style={{
                  cursor: 'pointer',
                  padding: 10,
                  borderRadius: 6,
                  background: p.id === activeId ? '#e6f4ff' : undefined,
                }}
              >
                <List.Item.Meta
                  title={
                    <Space>
                      <Tag color="blue">{p.key}</Tag>
                      <span>{p.name}</span>
                    </Space>
                  }
                  description={p.description}
                />
              </List.Item>
            )}
          />
        </Card>
      </Col>

      <Col span={18}>
        {detail?.project && (
          <Card
            title={`${detail.project.key} · ${detail.project.name}`}
            extra={canEditProject && (
              <Button type="primary" icon={<SaveOutlined />} loading={saveCfgMut.isPending} onClick={() => saveCfgMut.mutate()}>
                保存 Project Agent 配置
              </Button>
            )}
          >
            <Form form={cfgForm} layout="vertical" disabled={!canEditProject}>
              <Tabs
                items={[
                  ...(isSuperAdmin ? [{
                    key: 'members',
                    label: '项目成员',
                    children: (
                      <List
                        header={<Button onClick={() => setNewUserOpen(true)}>新建账号</Button>}
                        dataSource={(users?.items ?? []).filter((user) => user.role !== 'super_admin')}
                        renderItem={(user) => (
                          <List.Item
                            actions={[
                              <Switch
                                key="membership"
                                aria-label={`${user.username} 的项目访问权限`}
                                checked={members?.user_ids.includes(user.id) ?? false}
                                disabled={!members || memberMut.isPending}
                                onChange={(member) => memberMut.mutate({ projectId: activeId, userId: user.id, member })}
                              />,
                            ]}
                          >
                            <List.Item.Meta title={user.display_name || user.username} description={user.username} />
                          </List.Item>
                        )}
                      />
                    ),
                  }] : []),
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
                              所有模型与供应商均统一在 <Link to="/system">系统设置 → LLM 供应商与模型</Link> 中维护；此处仅选择本项目各角色使用的模型（留空则继承系统默认）。
                            </span>
                          }
                        />
                        <Row gutter={16}>
                          <Col span={8}>
                            <Form.Item name={['models', 'default']} label="Project 级默认模型">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={8}>
                            <Form.Item name={['models', 'dispatcher']} label="调度 Agent 模型">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={8}>
                            <Form.Item name={['models', 'ticket']} label="工单 Agent 模型">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={8}>
                            <Form.Item name={['models', 'curator']} label="总结 Agent 模型">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={8}>
                            <Form.Item name={['models', 'memory_reflect']} label="记忆反思模型">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={8}>
                            <Form.Item name={['models', 'vision']} label="视觉理解 (Vision)">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={8}>
                            <Form.Item name={['models', 'ocr']} label="高精度 OCR 模型">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={8}>
                            <Form.Item name={['models', 'asr']} label="语音转写 (ASR)">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={8}>
                            <Form.Item name={['models', 'rerank']} label="检索重排 (Rerank)">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                        </Row>
                        <Card size="small" title="当前实际生效模型与继承来源">
                          <Space wrap>
                            {Object.entries(detail.resolved_models ?? {}).map(([role, info]) => (
                              <Tag key={role} color="geekblue">
                                {role}: {info.profile_name} ({info.profile.model}) · 来源: {info.source}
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
                          <Form.Item name={['dispatcher', 'lookback_minutes']} label="@ 触发回溯时间窗 (分钟)" extra="默认 30 分钟">
                            <InputNumber min={5} max={240} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['dispatcher', 'lookback_max_messages']} label="回溯最多消息数" extra="默认 50 条">
                            <InputNumber min={10} max={200} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['dispatcher', 'quick_answer_min_score']} label="快速答复最低命中分" extra="默认 0.85">
                            <InputNumber min={0.5} max={1} step={0.05} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['dispatcher', 'allow_quick_answer']} label="允许知识库高置信快速答复" valuePropName="checked">
                            <Switch />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['correlation', 'affinity_window_minutes']} label="同人消息归属时间窗 (分钟)" extra="默认 30 分钟">
                            <InputNumber min={5} max={180} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['correlation', 'answer_window_minutes']} label="回答追问时间窗 (分钟)" extra="默认 120 分钟">
                            <InputNumber min={15} max={720} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['correlation', 'file_lead_window_minutes']} label="文件邻近归属窗 (分钟)" extra="默认 10 分钟">
                            <InputNumber min={1} max={60} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['correlation', 'auto_attach_min_score']} label="被动静默归入阈值" extra="默认 0.80">
                            <InputNumber min={0.5} max={1} step={0.05} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={24}>
                          <Form.Item name={['dispatcher', 'extra_prompt']} label="调度 Agent 项目级附加提示词">
                            <Input.TextArea rows={3} placeholder="补充本项目的特殊受理规范或业务话术要求..." />
                          </Form.Item>
                        </Col>
                      </Row>
                    ),
                  },
                  {
                    key: 'ticket_lifecycle',
                    label: '工单 Agent 与生命周期',
                    children: (
                      <Row gutter={16}>
                        <Col span={8}>
                          <Form.Item name={['ticket_agent', 'max_steps_per_run']} label="单次运行最大步数" extra="推荐 40 步（防空转）">
                            <InputNumber min={5} max={120} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['ticket_agent', 'max_tokens_per_run']} label="单次运行 Token 上限" extra="推荐 800,000">
                            <InputNumber min={50000} max={5000000} step={100000} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['ticket_agent', 'max_minutes_per_run']} label="单次运行最长时长 (分钟)" extra="推荐 15 分钟">
                            <InputNumber min={3} max={60} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['ticket_agent', 'max_tokens_per_ticket']} label="单工单累计 Token 上限" extra="推荐 3,000,000">
                            <InputNumber min={200000} max={20000000} step={200000} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['ticket_agent', 'max_concurrent']} label="本项目最大并发活跃工单" extra="默认 3">
                            <InputNumber min={1} max={20} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['lifecycle', 'max_investigation_minutes']} label="排查超时兜底 (分钟)" extra="超期触发升级/提醒，推荐 45 分钟">
                            <InputNumber min={10} max={240} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={6}>
                          <Form.Item name={['lifecycle', 'intake_ttl_minutes']} label="受理线索作废 (分钟)" extra="默认 120">
                            <InputNumber min={15} max={720} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={6}>
                          <Form.Item name={['lifecycle', 'followup_after_hours']} label="待补充二次提醒 (小时)" extra="默认 24">
                            <InputNumber min={1} max={168} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={6}>
                          <Form.Item name={['lifecycle', 'waiting_info_autoclose_hours']} label="待补充超时关闭 (小时)" extra="默认 72">
                            <InputNumber min={12} max={720} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={6}>
                          <Form.Item name={['lifecycle', 'answered_autoclose_days']} label="已答复自动关闭 (天)" extra="默认 3 天（已确认缺陷不自动关）">
                            <InputNumber min={1} max={30} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={24}>
                          <Form.Item name={['ticket_agent', 'extra_prompt']} label="工单 Agent 项目级附加提示词">
                            <Input.TextArea rows={3} placeholder="补充本项目的排查关注点、日志目录约定等..." />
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
                          <Form.Item name={['curator', 'nightly_cron']} label="公共知识夜间整理 Cron">
                            <Input placeholder="0 2 * * *" />
                          </Form.Item>
                        </Col>
                        <Col span={6}>
                          <Form.Item name={['memory', 'auto_reflect_enabled']} label="启用私有记忆自学习" valuePropName="checked">
                            <Switch />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['memory', 'reflect_cron']} label="私有记忆反思 Cron">
                            <Input placeholder="0 3 * * *" />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['memory', 'max_chars_per_role']} label="单角色 MEMORY.md 字数上限" extra="默认 4000">
                            <InputNumber min={1000} max={20000} step={500} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col span={8}>
                          <Form.Item name={['sandbox', 'image']} label="沙箱镜像覆写（留空继承系统）">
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
                                { value: 'remind_only', label: '仅二次催办（推荐）' },
                                { value: 'escalate', label: '自动转人工（AI 静默）' },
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
                          <Form.Item name={['notify_policy', 'escalation_webhook_url']} label="转人工通知 Webhook（钉钉群/告警系统）">
                            <Input placeholder="https://oapi.dingtalk.com/robot/send?access_token=..." />
                          </Form.Item>
                        </Col>
                        <Col span={12}>
                          <Form.Item name={['notify_policy', 'tech_assist_webhook_url']} label="技术协助 (HITL) 通知 Webhook">
                            <Input placeholder="留空沿用转人工 Webhook" />
                          </Form.Item>
                        </Col>
                        <Col span={12}>
                          <Form.Item name={['notify_policy', 'issue_confirmed_webhook_url']} label="已确认缺陷通知 Webhook">
                            <Input placeholder="留空沿用转人工 Webhook" />
                          </Form.Item>
                        </Col>
                        <Col span={12}>
                          <Form.Item name={['notify_policy', 'notify_emails']} label="通知邮箱（多个用逗号分隔）">
                            <Input placeholder="dev1@corp.com, lead@corp.com" />
                          </Form.Item>
                        </Col>
                      </Row>
                    ),
                  },
                  {
                    key: 'profile',
                    label: 'Project 档案',
                    children: (
                      <Space direction="vertical" style={{ width: '100%' }} size={12}>
                        <Typography.Text type="secondary">
                          作为本 Project 所有 Agent 的常驻上下文（业务简介、模块划分、术语、部署架构等）。
                        </Typography.Text>
                        <Input.TextArea
                          rows={12}
                          style={{ fontFamily: 'monospace' }}
                          value={profileMD}
                          onChange={(e) => setProfileMD(e.target.value)}
                        />
                        <Button type="primary" loading={saveProfileMut.isPending} onClick={() => saveProfileMut.mutate()}>
                          保存 Project 档案
                        </Button>
                      </Space>
                    ),
                  },
                  {
                    key: 'memory',
                    label: 'Agent 私有记忆 (Role Memory)',
                    children: (
                      <Space direction="vertical" style={{ width: '100%' }} size={12}>
                        <Row justify="space-between" align="middle">
                          <Col>
                            <Space>
                              <Typography.Text strong>选择 Agent 角色：</Typography.Text>
                              <Select<AgentRole>
                                value={memRole}
                                onChange={setMemRole}
                                style={{ width: 240 }}
                                options={(['dispatcher', 'ticket', 'curator'] as AgentRole[]).map((r) => ({
                                  value: r,
                                  label: ROLE_LABELS[r],
                                }))}
                              />
                            </Space>
                          </Col>
                          {me?.user.role === 'super_admin' && <Col>
                            <Button icon={<SyncOutlined />} loading={reflectMut.isPending} onClick={() => reflectMut.mutate({ projectId: activeId, role: memRole })}>
                              立即触发反思自学习
                            </Button>
                          </Col>}
                        </Row>

                        <Alert
                          type="info"
                          showIcon
                          message="独立于公共知识库：记录行为经验（何时追问、何时走技术协助、回复禁忌等）。Pinned 区块受代码保护，定时自学习仅更新 Learned 区块。"
                        />

                        <Input.TextArea
                          rows={12}
                          style={{ fontFamily: 'monospace', fontSize: 13 }}
                          value={memContent}
                          onChange={(e) => setMemContent(e.target.value)}
                        />

                        <Row gutter={12}>
                          <Col flex="auto">
                            <Input
                              placeholder="本次修改备注（将写入 Git commit）"
                              value={memSummary}
                              onChange={(e) => setMemSummary(e.target.value)}
                            />
                          </Col>
                          <Col>
                            <Button type="primary" loading={saveMemMut.isPending} onClick={() => saveMemMut.mutate()}>
                              保存并提交 Git
                            </Button>
                          </Col>
                        </Row>

                        <Card size="small" title="变更历史（Git 留痕，支持一键回滚）">
                          <List
                            size="small"
                            dataSource={memChanges?.items ?? []}
                            renderItem={(c) => (
                              <List.Item
                                actions={
                                  c.git_commit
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
                  {
                    key: 'kb_import',
                    label: '知识库导入 (迁移 Agent)',
                    children: (
                      <Space direction="vertical" style={{ width: '100%' }} size={16}>
                        <Alert
                          type="info"
                          showIcon
                          message="跨 Agent 记忆迁移式导入：上传外部知识库 .zip 后，将由独立的「知识库迁移智能体」逐篇阅读、结合本项目档案与现有知识库去重合并，重新按 Mendora 规范格式（YAML Frontmatter + 分类目录）写入并提交 Git。"
                        />

                        <Card size="small" title="上传外部知识库压缩包 (.zip)">
                          <Space direction="vertical" style={{ width: '100%' }} size={12}>
                            <Upload.Dragger
                              accept=".zip"
                              maxCount={1}
                              fileList={importFileList}
                              beforeUpload={() => false}
                              onChange={({ fileList }) => setImportFileList(fileList.slice(-1))}
                            >
                              <p className="ant-upload-drag-icon">
                                <InboxOutlined />
                              </p>
                              <p className="ant-upload-text">点击或拖拽 .zip 知识库压缩包到此处</p>
                              <p className="ant-upload-hint">
                                支持 Markdown / TXT / HTML（Confluence、Notion 导出）/ YAML / JSON / CSV 等文本资料，内置防压缩炸弹与路径安全校验
                              </p>
                            </Upload.Dragger>

                            <Input.TextArea
                              rows={3}
                              placeholder="可选：给迁移智能体的背景说明或迁移要求（例如：重点提炼线上报错排查手册，忽略 2023 年前的旧版本文档，遇到与现有条目冲突以新文档为准）"
                              value={importInstructions}
                              onChange={(e) => setImportInstructions(e.target.value)}
                            />

                            <Space>
                              <Button
                                type="primary"
                                loading={importKBMut.isPending}
                                disabled={importFileList.length === 0}
                                onClick={() => importKBMut.mutate()}
                              >
                                启动知识库迁移智能体
                              </Button>
                              <Link to="/knowledge">
                                <Button>前往知识库查看与回滚</Button>
                              </Link>
                            </Space>
                          </Space>
                        </Card>

                        <Card size="small" title={`迁移任务记录 (${kbImportsData?.items?.length ?? 0})`}>
                          <List
                            dataSource={kbImportsData?.items ?? []}
                            locale={{ emptyText: '暂无知识库迁移记录，上传 .zip 后即可启动迁移智能体' }}
                            renderItem={(job) => {
                              const st = IMPORT_STATUS_TAG[job.status] ?? { color: 'default', label: job.status };
                              return (
                                <List.Item>
                                  <Space direction="vertical" style={{ width: '100%' }} size={8}>
                                    <Row justify="space-between" align="middle">
                                      <Col>
                                        <Space wrap>
                                          <Tag color={st.color}>{st.label}</Tag>
                                          <Typography.Text strong>{job.filename}</Typography.Text>
                                          <Tag>{job.id}</Tag>
                                          {job.model && <Tag color="geekblue">{job.model}</Tag>}
                                        </Space>
                                      </Col>
                                      <Col>
                                        <Space>
                                          <Typography.Text type="secondary">
                                            源文件 {job.source_files?.length ?? 0} · 写入 {job.written_docs?.length ?? 0} · 跳过{' '}
                                            {job.skipped_items?.length ?? 0} · 步数 {job.steps}
                                          </Typography.Text>
                                          {job.run_id && (
                                            <Button
                                              size="small"
                                              onClick={() => setTraceRunId(traceRunId === job.run_id ? '' : job.run_id || '')}
                                            >
                                              {traceRunId === job.run_id ? '收起轨迹' : '查看 Agent 轨迹'}
                                            </Button>
                                          )}
                                        </Space>
                                      </Col>
                                    </Row>

                                    {job.error && <Alert type="error" showIcon message={job.error} />}
                                    {job.summary && <Typography.Paragraph style={{ marginBottom: 0 }}>{job.summary}</Typography.Paragraph>}

                                    {(job.written_docs?.length ?? 0) > 0 && (
                                      <Collapse
                                        size="small"
                                        items={[
                                          {
                                            key: 'written',
                                            label: `已重构写入的知识条目 (${job.written_docs?.length ?? 0})`,
                                            children: (
                                              <List
                                                size="small"
                                                dataSource={job.written_docs ?? []}
                                                renderItem={(d) => (
                                                  <List.Item>
                                                    <Space wrap>
                                                      <Tag color={d.op === 'created' ? 'green' : 'blue'}>
                                                        {d.op === 'created' ? '新建' : '合并更新'}
                                                      </Tag>
                                                      <Tag>{d.type}</Tag>
                                                      <Typography.Text strong>{d.title}</Typography.Text>
                                                      <code>{d.path}</code>
                                                      {d.git_commit && <Tag>{d.git_commit}</Tag>}
                                                      {d.reason && <Typography.Text type="secondary">{d.reason}</Typography.Text>}
                                                    </Space>
                                                  </List.Item>
                                                )}
                                              />
                                            ),
                                          },
                                        ]}
                                      />
                                    )}

                                    {(job.skipped_items?.length ?? 0) > 0 && (
                                      <Collapse
                                        size="small"
                                        items={[
                                          {
                                            key: 'skipped',
                                            label: `智能体跳过的源文件 (${job.skipped_items?.length ?? 0})`,
                                            children: (
                                              <List
                                                size="small"
                                                dataSource={job.skipped_items ?? []}
                                                renderItem={(s) => (
                                                  <List.Item>
                                                    <Space>
                                                      <code>{s.source_path}</code>
                                                      <Typography.Text type="secondary">{s.reason}</Typography.Text>
                                                    </Space>
                                                  </List.Item>
                                                )}
                                              />
                                            ),
                                          },
                                        ]}
                                      />
                                    )}

                                    {(job.warnings?.length ?? 0) > 0 && (
                                      <Alert
                                        type="warning"
                                        showIcon
                                        message="注意事项 / 人工复核建议"
                                        description={
                                          <ul style={{ margin: 0, paddingLeft: 18 }}>
                                            {job.warnings?.map((w, idx) => (
                                              <li key={idx}>{w}</li>
                                            ))}
                                          </ul>
                                        }
                                      />
                                    )}

                                    {traceRunId && traceRunId === job.run_id && (
                                      <Card size="small" title={`迁移智能体执行轨迹 (${job.run_id})`}>
                                        <List
                                          size="small"
                                          dataSource={traceEventsData?.items ?? []}
                                          locale={{ emptyText: '等待事件...' }}
                                          renderItem={(ev) => (
                                            <List.Item>
                                              <Space direction="vertical" style={{ width: '100%' }} size={2}>
                                                <Space>
                                                  <Tag>#{ev.seq}</Tag>
                                                  <Tag color="purple">{ev.type}</Tag>
                                                  <Typography.Text type="secondary">{ev.created_at}</Typography.Text>
                                                </Space>
                                                <Typography.Text code style={{ fontSize: 12, wordBreak: 'break-all' }}>
                                                  {JSON.stringify(ev.payload).slice(0, 400)}
                                                </Typography.Text>
                                              </Space>
                                            </List.Item>
                                          )}
                                        />
                                      </Card>
                                    )}
                                  </Space>
                                </List.Item>
                              );
                            }}
                          />
                        </Card>
                      </Space>
                    ),
                  },
                ]}
              />
            </Form>
          </Card>
        )}
      </Col>
      {isSuperAdmin && (
        <Modal
          title="新建账号"
          open={newUserOpen}
          okText="创建"
          confirmLoading={createUserMut.isPending}
          onOk={() => newUserForm.submit()}
          onCancel={() => {
            setNewUserOpen(false);
            newUserForm.resetFields();
          }}
        >
          <Form form={newUserForm} layout="vertical" initialValues={{ role: 'engineer' }} onFinish={createUserMut.mutate}>
            <Form.Item name="username" label="账号" rules={[{ required: true }]}>
              <Input autoComplete="off" />
            </Form.Item>
            <Form.Item name="display_name" label="姓名" rules={[{ required: true }]}>
              <Input />
            </Form.Item>
            <Form.Item name="password" label="初始密码" extra="12 至 72 字节" rules={[{ required: true }]}>
              <Input.Password autoComplete="new-password" />
            </Form.Item>
            <Form.Item name="role" label="角色" rules={[{ required: true }]}>
              <Select options={[
                { value: 'project_admin', label: '项目管理员' },
                { value: 'engineer', label: '研发' },
                { value: 'viewer', label: '只读' },
              ]} />
            </Form.Item>
            <Form.Item name="dingtalk_user_id" label="钉钉用户 ID">
              <Input />
            </Form.Item>
          </Form>
        </Modal>
      )}
    </Row>
  );
}
