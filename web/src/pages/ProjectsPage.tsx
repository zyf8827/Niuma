import { RollbackOutlined, SaveOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Col,
  Form,
  Input,
  InputNumber,
  List,
  Popconfirm,
  Row,
  Select,
  Space,
  Switch,
  Tabs,
  Tag,
  Typography,
  message,
} from 'antd';
import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { api } from '../api/client';
import type { AgentRole, ProjectAgentConfig } from '../types/domain';

const ROLE_LABELS: Record<AgentRole, string> = {
  dispatcher: '调度 Agent (Dispatcher)',
  ticket: '工单 Agent (Ticket)',
  curator: '总结 Agent (Curator)',
  memory_reflect: '记忆反思任务 (Reflection)',
};

export function ProjectsPage() {
  const qc = useQueryClient();
  const { data: listData } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const { data: sysCfg } = useQuery({ queryKey: ['system-config'], queryFn: api.getSystemConfig });

  const projects = listData?.items ?? [];
  const [selectedId, setSelectedId] = useState<string>('');
  const activeId = selectedId || projects[0]?.id || '';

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
  const [cfgForm] = Form.useForm<ProjectAgentConfig>();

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
    mutationFn: () => api.triggerMemoryReflect(activeId, memRole),
    onSuccess: (res) => message.success(res.message),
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
            extra={
              <Button type="primary" icon={<SaveOutlined />} loading={saveCfgMut.isPending} onClick={() => saveCfgMut.mutate()}>
                保存 Project Agent 配置
              </Button>
            }
          >
            <Form form={cfgForm} layout="vertical">
              <Tabs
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
                            <Form.Item name={['models', 'embedding']} label="多模态/文本 Embedding">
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
                          <Col>
                            <Button icon={<SyncOutlined />} loading={reflectMut.isPending} onClick={() => reflectMut.mutate()}>
                              立即触发反思自学习
                            </Button>
                          </Col>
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
                ]}
              />
            </Form>
          </Card>
        )}
      </Col>
    </Row>
  );
}
