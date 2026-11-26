import { SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Col,
  Form,
  Input,
  List,
  Row,
  Select,
  Space,
  Tabs,
  Tag,
  Typography,
  message,
} from 'antd';
import { useEffect, useState } from 'react';
import { api } from '../api/client';
import type { AgentRole } from '../types/domain';

const ROLE_LABELS: Record<AgentRole, string> = {
  dispatcher: '调度 Agent (Dispatcher)',
  ticket: '工单 Agent (Ticket)',
  curator: '总结 Agent (Curator)',
  memory_reflect: '记忆反思任务 (Reflection)',
};

export function ProjectsPage() {
  const qc = useQueryClient();
  const { data: listData } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const { data: sysDefaults } = useQuery({ queryKey: ['system-defaults'], queryFn: api.getSystemDefaults });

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

  const [memContent, setMemContent] = useState('');
  const [memSummary, setMemSummary] = useState('');
  const [modelForm] = Form.useForm();

  useEffect(() => {
    if (memData) setMemContent(memData.content);
  }, [memData]);

  useEffect(() => {
    if (detail?.project) {
      modelForm.setFieldsValue(detail.project.agent_config.models);
    }
  }, [detail, modelForm]);

  const saveModelMut = useMutation({
    mutationFn: (models: Record<string, string>) => {
      if (!detail?.project) throw new Error('no project');
      return api.updateAgentConfig(activeId, { ...detail.project.agent_config, models });
    },
    onSuccess: () => {
      message.success('Agent 模型配置已保存');
      qc.invalidateQueries({ queryKey: ['project', activeId] });
    },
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

  const reflectMut = useMutation({
    mutationFn: () => api.triggerMemoryReflect(activeId, memRole),
    onSuccess: (res) => message.success(res.message),
  });

  const profileOptions = [
    { value: '', label: '继承默认（Project/系统默认）' },
    ...Object.entries(sysDefaults?.llm.model_profiles ?? {}).map(([k, v]) => ({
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
          <Card title={`${detail.project.key} · ${detail.project.name}`}>
            <Tabs
              items={[
                {
                  key: 'models',
                  label: 'Agent LLM 配置（独立覆盖 / 继承默认）',
                  children: (
                    <Space direction="vertical" style={{ width: '100%' }} size={16}>
                      <Alert
                        type="info"
                        showIcon
                        message="解析优先级：Project 角色覆写 > Project 默认 > 系统角色默认 > 系统全局默认。留空即自动继承。"
                      />
                      <Form form={modelForm} layout="vertical" onFinish={(v) => saveModelMut.mutate(v)}>
                        <Row gutter={16}>
                          <Col span={12}>
                            <Form.Item name="default" label="Project 级默认 LLM">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={12}>
                            <Form.Item name="dispatcher" label="调度 Agent LLM">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={12}>
                            <Form.Item name="ticket" label="工单 Agent LLM">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                          <Col span={12}>
                            <Form.Item name="curator" label="总结 Agent LLM">
                              <Select options={profileOptions} />
                            </Form.Item>
                          </Col>
                        </Row>
                        <Button type="primary" htmlType="submit" loading={saveModelMut.isPending}>
                          保存模型配置
                        </Button>
                      </Form>
                      <Card size="small" title="当前实际生效模型">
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
                  key: 'memory',
                  label: 'Agent 私有记忆（Role Memory · 自学习与人工编辑）',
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
                        message="独立于公共知识库：用于沉淀该角色的行为经验（何时追问、何时走技术协助、回复禁忌等）。Pinned 区块受保护，定时自学习仅更新 Learned 区块。"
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

                      <Card size="small" title="变更历史（Git 留痕，支持回滚）">
                        <List
                          size="small"
                          dataSource={memChanges?.items ?? []}
                          renderItem={(c) => (
                            <List.Item>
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
        )}
      </Col>
    </Row>
  );
}
