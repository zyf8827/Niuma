import { BugOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Alert, Button, Card, Col, Form, Input, Row, Select, Space, Spin, Switch, Tag, Typography, message } from 'antd';
import { useEffect, useState } from 'react';
import { api } from '../api/client';
import type { IMAccount, IMPlatform } from '../types/domain';
import { IMAccountDebug } from './IMAccountDebug';

const platformNames: Record<IMPlatform, string> = { dingtalk: '钉钉', feishu: '飞书', wecom: '企业微信' };

type AccountFields = Pick<IMAccount, 'platform' | 'name' | 'mode' | 'app_key' | 'robot_code' | 'enabled' | 'pull_context' | 'dws_group_ids'> & {
  app_secret?: string;
  callback_token?: string;
  callback_aes_key?: string;
};

type AccountUpdate = Parameters<typeof api.saveIMAccount>[2];

export function ProjectIMAccounts({ projectId }: { projectId: string }) {
  const [adding, setAdding] = useState(false);
  const [debugId, setDebugId] = useState<string>();
  const queryClient = useQueryClient();
  const queryKey = ['project-im-accounts', projectId];
  const accounts = useQuery({ queryKey, queryFn: () => api.listIMAccounts(projectId), refetchInterval: 10000 });
  const items = accounts.data?.items ?? [];
  const debugAccount = items.find((account) => account.id === debugId);

  const updateAccount = (saved: IMAccount) => {
    queryClient.setQueryData<{ items: IMAccount[] }>(queryKey, (previous) => ({
      items: previous?.items.some((account) => account.id === saved.id)
        ? previous.items.map((account) => account.id === saved.id ? saved : account)
        : [...(previous?.items ?? []), saved],
    }));
    void queryClient.invalidateQueries({ queryKey });
    void queryClient.invalidateQueries({ queryKey: ['agent-runtime'] });
  };

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Space wrap style={{ display: 'flex', justifyContent: 'space-between' }}>
        <Typography.Text strong>项目接入账号</Typography.Text>
        <Space wrap>
          {items.length > 0 && (
            <Button icon={<ReloadOutlined />} loading={accounts.isFetching} onClick={() => accounts.refetch()}>
              刷新状态
            </Button>
          )}
          <Button type="primary" aria-label="添加机器人" icon={<PlusOutlined />} disabled={adding || accounts.isPending} onClick={() => setAdding(true)}>
            添加机器人
          </Button>
        </Space>
      </Space>
      {accounts.isPending && <Spin size="small" />}
      {accounts.isError && <Alert type="error" showIcon message="无法读取接入账号" />}
      {!accounts.isPending && !accounts.isError && !adding && items.length === 0 && (
        <Typography.Text type="secondary">此项目还没有机器人。</Typography.Text>
      )}
      {adding && (
        <IMAccountForm
          projectId={projectId}
          onSaved={(account) => { updateAccount(account); setAdding(false); }}
          onCancel={() => setAdding(false)}
        />
      )}
      {items.map((account) => (
        <IMAccountForm key={account.id} projectId={projectId} account={account} onSaved={updateAccount} onDebug={() => setDebugId(account.id)} />
      ))}
      {debugAccount && (
        <IMAccountDebug
          key={debugAccount.id}
          projectId={projectId}
          accountId={debugAccount.id}
          title={`${debugAccount.name} · ${platformNames[debugAccount.platform]}机器人调试`}
          onClose={() => setDebugId(undefined)}
        />
      )}
    </Space>
  );
}

function IMAccountForm({
  projectId,
  account,
  onSaved,
  onCancel,
  onDebug,
}: {
  projectId: string;
  account?: IMAccount;
  onSaved: (account: IMAccount) => void;
  onCancel?: () => void;
  onDebug?: () => void;
}) {
  const [form] = Form.useForm<AccountFields>();
  const [draftRevision, setDraftRevision] = useState<number>();
  const [manualGroupIDs, setManualGroupIDs] = useState('');
  const platform = Form.useWatch('platform', form) ?? account?.platform ?? 'dingtalk';
  const pulling = Form.useWatch('pull_context', form) ?? account?.pull_context ?? false;
  const initialValues = account ?? { platform: 'dingtalk', mode: 'http', enabled: true, pull_context: false, dws_group_ids: [] };
  const dwsGroups = useQuery({ queryKey: ['dws-groups'], queryFn: api.listDwsGroups, enabled: false });
  const dwsGroupOptions = (dwsGroups.data?.items ?? []).map(({ conversation_id, name }) => ({
    value: conversation_id,
    label: name === conversation_id ? name : `${name}（${conversation_id}）`,
  }));
  useEffect(() => {
    if (draftRevision === undefined && account) {
      form.setFieldsValue(account);
    }
  }, [account, draftRevision, form]);
  const save = useMutation({
    mutationFn: (body: AccountUpdate) => api.saveIMAccount(projectId, account?.id, body),
    onSuccess: (saved, change) => {
      onSaved(saved);
      if (change.name !== undefined && account) {
        form.setFieldsValue({ app_secret: '', callback_token: '', callback_aes_key: '' });
        setDraftRevision(undefined);
      }
      if (change.name === undefined && draftRevision === change.revision) setDraftRevision(saved.revision);
      message.success(change.name !== undefined ? '机器人配置已保存' : saved.enabled ? '机器人已启用' : '机器人已停用');
    },
    onError: (error: Error) => message.error(error.message),
  });

  const submit = ({ dws_group_ids, pull_context, callback_aes_key, ...values }: AccountFields) => {
    save.mutate({
      ...values,
      revision: draftRevision ?? account?.revision,
      mode: platform === 'dingtalk' ? values.mode : 'http',
      ...(callback_aes_key?.trim() ? { callback_aes_key } : {}),
      ...(platform === 'dingtalk' ? { dws_group_ids, pull_context } : {}),
    });
  };

  const addGroupIDs = (value: string) => {
    const ids = value.split(/[\s,，]+/).filter(Boolean);
    if (!ids.length) return;
    form.setFieldValue('dws_group_ids', [...new Set([...(form.getFieldValue('dws_group_ids') ?? []), ...ids])]);
    if (draftRevision === undefined && account) setDraftRevision(account.revision);
    setManualGroupIDs('');
  };

  return (
    <Card
      size="small"
      title={account ? <Space wrap>{account.name}<Tag>{platformNames[account.platform]}</Tag></Space> : '添加机器人'}
      extra={account && (
        <Space wrap>
          {account.enabled && <Tag color={account.mode === 'stream' && !account.online ? 'default' : 'blue'}>
            {account.mode === 'http' ? 'HTTP 回调' : account.online ? 'Stream 在线' : 'Stream 未连接'}
          </Tag>}
          <Switch
            aria-label={`${account.name}启停`}
            checkedChildren="启用"
            unCheckedChildren="停用"
            checked={account.enabled}
            loading={save.isPending}
            onChange={(enabled) => save.mutate({ enabled, revision: account.revision })}
          />
          <Button aria-label="机器人调试" icon={<BugOutlined />} onClick={onDebug}>机器人调试</Button>
        </Space>
      )}
    >
      <Form name={account?.id ?? 'new-im-account'} form={form} layout="vertical" disabled={save.isPending} initialValues={initialValues} onFinish={submit}
        onValuesChange={() => {
          if (draftRevision === undefined && account) setDraftRevision(account.revision);
        }}
      >
        <Row gutter={16}>
          <Col xs={24} md={12}>
            <Form.Item name="platform" label="机器人类型" rules={[{ required: true }]}>
              <Select disabled={Boolean(account)} options={Object.entries(platformNames).map(([value, label]) => ({ value, label }))}
                onChange={() => {
                  form.setFieldsValue({ mode: 'http', app_key: '', robot_code: '', app_secret: '', callback_token: '', callback_aes_key: '', dws_group_ids: [], pull_context: false });
                  setManualGroupIDs('');
                }} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="name" label="名称" extra="工单及公开链接会展示此名称" rules={[{ required: true }]}><Input /></Form.Item>
          </Col>
          {platform === 'dingtalk' && <Col xs={24} md={12}>
            <Form.Item name="mode" label="连接模式" rules={[{ required: true }]}>
              <Select options={[{ value: 'http', label: 'HTTP 回调' }, { value: 'stream', label: 'Stream 长连接' }]} />
            </Form.Item>
          </Col>}
          <Col xs={24} md={12}>
            <Form.Item name="app_key" label={platform === 'wecom' ? '企业 ID（CorpID）' : platform === 'feishu' ? 'App ID' : 'AppKey'} rules={[{ required: true }]}>
              <Input disabled={Boolean(account)} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="app_secret" label={platform === 'wecom' ? '自建应用 Secret' : 'App Secret'} rules={[{ required: !account?.has_app_secret }]}>
              <Input.Password autoComplete="new-password" placeholder={account?.has_app_secret ? '留空保留已保存的密钥' : undefined} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="robot_code" label={platform === 'wecom' ? '应用 AgentId' : platform === 'feishu' ? '机器人 Open ID' : 'RobotCode'} rules={[{ required: platform !== 'dingtalk' }]}>
              <Input disabled={platform === 'wecom' && Boolean(account)} />
            </Form.Item>
          </Col>
          {platform !== 'dingtalk' && <>
            <Col xs={24} md={12}>
              <Form.Item name="callback_token" label={platform === 'feishu' ? 'Verification Token' : '接收消息 Token'} preserve={false} rules={[{ required: !account?.has_callback_token }]}>
                <Input.Password autoComplete="new-password" placeholder={account?.has_callback_token ? '留空保留已保存的 Token' : undefined} />
              </Form.Item>
            </Col>
            <Col xs={24} md={12}>
              <Form.Item name="callback_aes_key" label={platform === 'feishu' ? 'Encrypt Key（启用加密时填写）' : 'EncodingAESKey'} preserve={false} rules={[{ required: platform === 'wecom' && !account?.has_callback_aes_key }]}>
                <Input.Password autoComplete="new-password" placeholder={account?.has_callback_aes_key ? '留空保留已保存的密钥' : undefined} />
              </Form.Item>
            </Col>
          </>}
          {platform === 'dingtalk' && <Col span={24} style={{ marginBottom: 16 }}>
            <Card size="small" type="inner" title="dws 设置">
              <Form.Item
                name="pull_context"
                label="启用 dws 拉取"
                extra="助理账号定时读取所选群的消息，供调度 Agent 回看。拉取间隔在系统设置统一配置。"
                valuePropName="checked"
                layout="horizontal"
              >
                <Switch />
              </Form.Item>
              <Form.Item
                name="dws_group_ids"
                label="dws 拉取群"
                rules={[{ required: pulling, type: 'array', min: 1, message: '请选择群或填写会话 ID' }]}
                extra="群清单仅用于 dws 拉取。"
                style={{ marginBottom: 8 }}
              >
                <Select
                  mode="multiple"
                  allowClear
                  optionFilterProp="label"
                  options={dwsGroupOptions}
                  placeholder="加载群列表后可按群名或会话 ID 筛选"
                />
              </Form.Item>
              <Input.Search
                aria-label="手动填写群会话 ID"
                placeholder="手动填写群会话 ID，多个 ID 用逗号分隔"
                enterButton="添加 ID"
                value={manualGroupIDs}
                onChange={(event) => setManualGroupIDs(event.target.value)}
                onSearch={(value, event) => {
                  event?.preventDefault();
                  addGroupIDs(value);
                }}
                style={{ marginBottom: 8 }}
              />
              <Button size="small" icon={<ReloadOutlined />} loading={dwsGroups.isFetching} onClick={() => dwsGroups.refetch()}>
                {dwsGroups.data ? '刷新 dws 群列表' : '从 dws 获取群列表'}
              </Button>
              {dwsGroups.isError && <Alert type="warning" showIcon style={{ marginTop: 8 }} message={dwsGroups.error.message} />}
              {dwsGroups.data?.items.length === 0 && <Typography.Text type="secondary" style={{ marginLeft: 8 }}>助理账号暂无可选群</Typography.Text>}
            </Card>
          </Col>}
          {!account && <Col span={24}>
            <Form.Item name="enabled" label="保存后启用" valuePropName="checked" layout="horizontal"><Switch /></Form.Item>
          </Col>}
        </Row>
        {account?.mode === 'http' && (
          <Space wrap size={6} style={{ display: 'flex', marginBottom: 16 }}>
            <Typography.Text type="secondary">HTTP 回调地址</Typography.Text>
            <Typography.Text code copyable style={{ overflowWrap: 'anywhere' }}>{account.webhook_url}</Typography.Text>
          </Space>
        )}
        <Space wrap>
          <Button type="primary" htmlType="submit" loading={save.isPending}>保存配置</Button>
          {onCancel && <Button onClick={onCancel} disabled={save.isPending}>取消</Button>}
        </Space>
      </Form>
    </Card>
  );
}
