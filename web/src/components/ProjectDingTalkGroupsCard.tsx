import { BugOutlined, CopyOutlined, DeleteOutlined, PlusOutlined, ReloadOutlined, SaveOutlined, SyncOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Col,
  Divider,
  Form,
  Input,
  Modal,
  Popconfirm,
  Row,
  Select,
  Space,
  Switch,
  Table,
  Tag,
  Typography,
  message,
} from 'antd';
import { useEffect, useState } from 'react';
import { api } from '../api/client';
import type { DingTalkBotConfig, DingTalkGroupBinding, DwsGroup, Project } from '../types/domain';
import { DingTalkMessageDebug } from './DingTalkMessageDebug';

export function ProjectDingTalkGroupsCard({
  project,
  canEdit,
  callbackURL,
  usingDefaultOrigin,
}: {
  project: Project;
  canEdit: boolean;
  callbackURL?: string;
  usingDefaultOrigin?: boolean;
}) {
  const qc = useQueryClient();
  const [addOpen, setAddOpen] = useState(false);
  const [debugOpen, setDebugOpen] = useState(false);
  const [dwsGroups, setDwsGroups] = useState<DwsGroup[]>([]);
  const [form] = Form.useForm();
  const [botForm] = Form.useForm();
  const watchedMode = (Form.useWatch('mode', botForm) as 'http' | 'stream' | undefined) ?? 'http';
  const watchedTriggerMode =
    (Form.useWatch('trigger_mode', form) as 'context' | 'mention' | undefined) ?? 'context';

  const groups = project.agent_config.dingtalk_groups ?? [];
  const { data: botStatus, refetch: refetchBotStatus, isFetching: fetchingBotStatus } = useQuery({
    queryKey: ['project-dingtalk-status', project.id],
    queryFn: () => api.getProjectDingTalkStatus(project.id),
    enabled: !!project.id,
    refetchInterval: 10000,
  });

  useEffect(() => {
    const bot = project.agent_config.dingtalk_bot;
    botForm.setFieldsValue({
      enabled: Boolean(bot?.enabled),
      mode: bot?.mode || 'http',
      app_key: bot?.app_key ?? '',
      app_secret: '',
      robot_code: bot?.robot_code ?? '',
    });
  }, [project.agent_config.dingtalk_bot, botForm]);

  const saveBotMut = useMutation({
    mutationFn: (vals: {
      enabled: boolean;
      mode: 'http' | 'stream';
      app_key?: string;
      app_secret?: string;
      robot_code?: string;
    }) => {
      const bot: DingTalkBotConfig = {
        enabled: Boolean(vals.enabled),
        mode: vals.mode || 'http',
        app_key: (vals.app_key ?? '').trim(),
        robot_code: (vals.robot_code ?? '').trim(),
        ...(vals.app_secret?.trim() ? { app_secret: vals.app_secret.trim() } : {}),
      };
      return api.updateAgentConfig(project.id, {
        ...project.agent_config,
        dingtalk_bot: bot,
      });
    },
    onSuccess: () => {
      message.success('项目钉钉机器人配置已保存');
      qc.invalidateQueries({ queryKey: ['project', project.id] });
      qc.invalidateQueries({ queryKey: ['project-dingtalk-status', project.id] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const saveGroupsMut = useMutation({
    mutationFn: (nextGroups: DingTalkGroupBinding[]) =>
      api.updateAgentConfig(project.id, {
        ...project.agent_config,
        dingtalk_groups: nextGroups,
      }),
    onSuccess: () => {
      message.success('钉钉群绑定已保存');
      qc.invalidateQueries({ queryKey: ['project', project.id] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const loadDwsMut = useMutation({
    mutationFn: api.listDwsGroups,
    onSuccess: (res) => {
      setDwsGroups(res.items ?? []);
      if ((res.items ?? []).length === 0) {
        message.info('当前 dws 助理账号暂未查到群聊');
      }
    },
    onError: (e: Error) => message.error(e.message),
  });

  const handleAdd = (vals: {
    conversation_id: string;
    name?: string;
    trigger_mode?: 'context' | 'mention';
    trigger_keywords?: string;
  }) => {
    const convID = vals.conversation_id.trim();
    if (groups.some((g) => g.conversation_id === convID)) {
      message.warning('该群已绑定到当前项目');
      return;
    }
    const triggerMode: 'context' | 'mention' = vals.trigger_mode ?? 'context';
    const keywords =
      triggerMode === 'mention'
        ? (vals.trigger_keywords ?? '')
            .split(/[,，]/)
            .map((s) => s.trim())
            .filter(Boolean)
        : [];
    const next: DingTalkGroupBinding = {
      conversation_id: convID,
      name: (vals.name ?? '').trim() || convID,
      enabled: true,
      trigger_mode: triggerMode,
      ...(keywords.length > 0 ? { trigger_keywords: keywords } : {}),
    };
    saveGroupsMut.mutate([...groups, next], {
      onSuccess: () => {
        setAddOpen(false);
        form.resetFields();
      },
    });
  };

  const changeGroupTriggerMode = (convID: string, triggerMode: 'context' | 'mention') => {
    saveGroupsMut.mutate(
      groups.map((g) => (g.conversation_id === convID ? { ...g, trigger_mode: triggerMode } : g)),
    );
  };

  const toggleGroup = (convID: string, enabled: boolean) => {
    saveGroupsMut.mutate(groups.map((g) => (g.conversation_id === convID ? { ...g, enabled } : g)));
  };

  const removeGroup = (convID: string) => {
    saveGroupsMut.mutate(groups.filter((g) => g.conversation_id !== convID));
  };

  const copyCallback = () => {
    if (!callbackURL) return;
    navigator.clipboard?.writeText(callbackURL);
    message.success('已复制回调地址');
  };

  return (
    <Space direction="vertical" size={20} style={{ width: '100%' }}>
      <Form form={botForm} layout="vertical" disabled={!canEdit} onFinish={(v) => saveBotMut.mutate(v)}>
        <div
          style={{
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'flex-start',
            gap: 12,
            flexWrap: 'wrap',
            marginBottom: 14,
          }}
        >
          <div>
            <Space wrap size={8}>
              <Typography.Text strong style={{ fontSize: 15 }}>
                企业内部应用机器人
              </Typography.Text>
              <Tag color={botStatus?.project_scoped ? 'blue' : 'default'}>
                {botStatus?.project_scoped ? '已启用' : '未启用'}
              </Tag>
              <Tag color={botStatus?.mode === 'stream' ? 'geekblue' : 'default'}>
                {botStatus?.mode === 'stream' ? 'Stream 长连接' : 'HTTP 回调'}
              </Tag>
              <Tag color={botStatus?.openapi_configured ? 'green' : 'default'}>
                OpenAPI {botStatus?.openapi_configured ? '已就绪' : '未配置'}
              </Tag>
              {botStatus?.mode === 'stream' && (
                <Tag
                  color={
                    botStatus.stream?.state === 'connected'
                      ? 'green'
                      : botStatus.stream?.state === 'error'
                        ? 'red'
                        : 'processing'
                  }
                >
                  Stream: {botStatus.stream?.state ?? 'stopped'}
                  {botStatus.stream?.messages_received ? ` · ${botStatus.stream.messages_received}条` : ''}
                </Tag>
              )}
            </Space>
            <div style={{ color: 'var(--mendora-muted)', fontSize: 12, marginTop: 4 }}>
              每个项目绑定独立机器人，同时处理群聊 @ 与 1 对 1 单聊消息，回复与代发自动回到原会话。
            </div>
          </div>

          <Space wrap size={10}>
            <Button size="small" icon={<BugOutlined />} disabled={false} onClick={() => setDebugOpen(true)}>
              消息调试
            </Button>
            <Form.Item name="enabled" valuePropName="checked" style={{ marginBottom: 0 }}>
              <Switch
                checkedChildren="启用"
                unCheckedChildren="停用"
                loading={saveBotMut.isPending}
                onChange={(checked) => {
                  if (!canEdit) return;
                  const vals = botForm.getFieldsValue();
                  const hasSecret =
                    Boolean(vals.app_secret?.trim()) || Boolean(project.agent_config.dingtalk_bot?.has_app_secret);
                  if (!checked || (Boolean(vals.app_key?.trim()) && hasSecret)) {
                    saveBotMut.mutate({ ...vals, enabled: checked });
                  } else {
                    message.info('请先填写 AppKey 与 AppSecret 后点击“保存配置”');
                  }
                }}
              />
            </Form.Item>
            <Button
              size="small"
              icon={<ReloadOutlined />}
              loading={fetchingBotStatus}
              disabled={false}
              onClick={() => refetchBotStatus()}
            >
              刷新状态
            </Button>
            {canEdit && (
              <Button
                size="small"
                type="primary"
                icon={<SaveOutlined />}
                loading={saveBotMut.isPending}
                onClick={() => botForm.submit()}
              >
                保存配置
              </Button>
            )}
          </Space>
        </div>

        <Row gutter={[16, 4]}>
          <Col xs={24} md={12}>
            <Form.Item name="mode" label="接入模式">
              <Select
                options={[
                  { value: 'http', label: 'HTTP 回调模式' },
                  { value: 'stream', label: 'Stream 长连接模式（WebSocket，无需公网 IP）' },
                ]}
              />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="robot_code" label="RobotCode（可选，留空同 AppKey）">
              <Input placeholder="留空默认与 AppKey 相同" allowClear />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="app_key" label="AppKey (ClientId)">
              <Input placeholder="dingxxxxxxxx" allowClear />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item
              name="app_secret"
              label="AppSecret (ClientSecret)"
              extra={
                project.agent_config.dingtalk_bot?.has_app_secret
                  ? '已配置（只写不回显，留空保留原值）'
                  : '用于回调验签、Stream 建连与 OpenAPI 回复'
              }
            >
              <Input.Password
                placeholder={project.agent_config.dingtalk_bot?.has_app_secret ? '已配置，留空保留原值' : '输入 AppSecret'}
                autoComplete="new-password"
              />
            </Form.Item>
          </Col>
        </Row>

        {watchedMode === 'http' && callbackURL ? (
          <div
            style={{
              padding: '10px 12px',
              borderRadius: 8,
              background: 'var(--mendora-surface-subtle)',
              border: '1px solid var(--mendora-border)',
            }}
          >
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <Space wrap size={6} style={{ minWidth: 0 }}>
                <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                  HTTP 回调地址：
                </Typography.Text>
                <Typography.Text code style={{ fontSize: 12, wordBreak: 'break-all' }}>
                  {callbackURL}
                </Typography.Text>
              </Space>
              <Button size="small" icon={<CopyOutlined />} onClick={copyCallback}>
                复制
              </Button>
            </div>
            {usingDefaultOrigin && (
              <div style={{ color: '#d97706', fontSize: 12, marginTop: 4 }}>
                当前未设置系统对外地址，按本机地址生成；正式部署请在「系统设置 → 基础设置」配置外部地址。
              </div>
            )}
          </div>
        ) : watchedMode === 'stream' ? (
          <Alert
            type={botStatus?.stream?.last_error ? 'error' : 'info'}
            showIcon
            message={
              botStatus?.stream?.last_error
                ? `Stream 连接异常：${botStatus.stream.last_error}`
                : 'Stream 模式无需公网 IP，保存配置并启用后系统将自动建立 WebSocket 长连接。'
            }
          />
        ) : null}
      </Form>

      <Divider style={{ margin: '4px 0' }} />

      <div>
        <div
          style={{
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            gap: 12,
            flexWrap: 'wrap',
            marginBottom: 12,
          }}
        >
          <div>
            <Typography.Text strong style={{ fontSize: 15 }}>
              dws 群历史轮询绑定（可选）
            </Typography.Text>
            <div style={{ color: 'var(--mendora-muted)', fontSize: 12, marginTop: 2 }}>
              可选能力：仅当需要由助理账号定时拉取“未 @ 机器人”的群上下文或关键词触发时绑定。
            </div>
          </div>
          {canEdit && (
            <Button size="small" type="primary" icon={<PlusOutlined />} onClick={() => setAddOpen(true)}>
              绑定钉钉群
            </Button>
          )}
        </div>

        <Table<DingTalkGroupBinding>
          size="small"
          rowKey="conversation_id"
          pagination={false}
          scroll={{ x: 'max-content' }}
          locale={{ emptyText: '暂未绑定轮询群（不影响机器人直接接收群 @ 与单聊消息）' }}
          dataSource={groups}
          columns={[
            { title: '群名称', dataIndex: 'name', width: 180 },
            {
              title: '会话 ID (openConversationId)',
              dataIndex: 'conversation_id',
              render: (v: string) => <Typography.Text code copyable>{v}</Typography.Text>,
            },
            {
              title: '触发方式',
              dataIndex: 'trigger_mode',
              width: 240,
              render: (_: unknown, row: DingTalkGroupBinding) => {
                const mode: 'context' | 'mention' = row.trigger_mode === 'context' ? 'context' : 'mention';
                return (
                  <Space direction="vertical" size={4}>
                    {canEdit ? (
                      <Select
                        size="small"
                        style={{ width: 170 }}
                        value={mode}
                        disabled={saveGroupsMut.isPending}
                        onChange={(val) => changeGroupTriggerMode(row.conversation_id, val)}
                        options={[
                          { value: 'context', label: '智能上下文判断' },
                          { value: 'mention', label: '仅 @ 助理 / 关键词' },
                        ]}
                      />
                    ) : (
                      <Tag color={mode === 'context' ? 'purple' : 'default'}>
                        {mode === 'context' ? '智能上下文判断' : '仅 @ 助理 / 关键词'}
                      </Tag>
                    )}
                    {mode === 'mention' && row.trigger_keywords && row.trigger_keywords.length > 0 && (
                      <Space wrap size={4}>
                        {row.trigger_keywords.map((k) => (
                          <Tag key={k} style={{ marginInlineEnd: 0 }}>
                            {k}
                          </Tag>
                        ))}
                      </Space>
                    )}
                  </Space>
                );
              },
            },
            {
              title: '启用',
              dataIndex: 'enabled',
              width: 80,
              render: (enabled: boolean, row) => (
                <Switch
                  size="small"
                  checked={enabled}
                  disabled={!canEdit || saveGroupsMut.isPending}
                  onChange={(val) => toggleGroup(row.conversation_id, val)}
                />
              ),
            },
            ...(canEdit
              ? [
                  {
                    title: '操作',
                    width: 80,
                    render: (_: unknown, row: DingTalkGroupBinding) => (
                      <Popconfirm title="确认解绑该钉钉群？" onConfirm={() => removeGroup(row.conversation_id)}>
                        <Button size="small" danger type="text" icon={<DeleteOutlined />} />
                      </Popconfirm>
                    ),
                  },
                ]
              : []),
          ]}
        />
      </div>

      <Modal
        title="绑定钉钉监听群"
        open={addOpen}
        onCancel={() => setAddOpen(false)}
        onOk={() => form.submit()}
        confirmLoading={saveGroupsMut.isPending}
      >
        <Form form={form} layout="vertical" initialValues={{ trigger_mode: 'context' }} onFinish={handleAdd}>
          <Space style={{ marginBottom: 12 }}>
            <Button icon={<SyncOutlined />} loading={loadDwsMut.isPending} onClick={() => loadDwsMut.mutate()}>
              从 dws 获取群列表
            </Button>
            {dwsGroups.length > 0 && (
              <Select
                style={{ width: 260 }}
                placeholder="选择已加入的钉钉群"
                showSearch
                optionFilterProp="label"
                options={dwsGroups.map((g) => ({
                  value: g.conversation_id,
                  label: `${g.name}${g.member_count ? ` (${g.member_count}人)` : ''}`,
                }))}
                onSelect={(convID: string) => {
                  const found = dwsGroups.find((g) => g.conversation_id === convID);
                  form.setFieldsValue({
                    conversation_id: convID,
                    name: found?.name ?? convID,
                  });
                }}
              />
            )}
          </Space>
          <Form.Item
            name="conversation_id"
            label="钉钉群会话 ID (openConversationId)"
            rules={[{ required: true, message: '请输入或选择群会话 ID' }]}
          >
            <Input placeholder="例如 cidXXXXXXXX==" />
          </Form.Item>
          <Form.Item name="name" label="群名称（便于识别）">
            <Input placeholder="例如 ERP 现场支持群" />
          </Form.Item>
          <Form.Item
            name="trigger_mode"
            label="触发方式"
            extra={
              watchedTriggerMode === 'context'
                ? '调度 Agent 会结合近期群聊上下文（含纯图片/视频与多人连续发言）和常识自主判断是否建单、归并工单或静默忽略；需要已配置调度 Agent 模型。'
                : '仅在 @ 助理/机器人，或消息包含下方触发关键词时进入调度 Agent。'
            }
          >
            <Select
              options={[
                { value: 'context', label: '智能上下文判断（推荐，无需关键词）' },
                { value: 'mention', label: '仅 @ 助理或关键词触发' },
              ]}
            />
          </Form.Item>
          {watchedTriggerMode === 'mention' && (
            <Form.Item
              name="trigger_keywords"
              label="触发关键词（可选，逗号分隔）"
              extra="纯 dws 轮询模式下，除 @ 助理外，消息包含这些词（如「提工单, 求助」）也会进入调度 Agent。"
            >
              <Input placeholder="提工单, 技术支持, 报错" />
            </Form.Item>
          )}
        </Form>
      </Modal>
      <DingTalkMessageDebug projectId={project.id} open={debugOpen} onClose={() => setDebugOpen(false)} />
    </Space>
  );
}
