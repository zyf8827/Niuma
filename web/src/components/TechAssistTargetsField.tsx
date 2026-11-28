import { MinusCircleOutlined, PlusOutlined } from '@ant-design/icons';
import { Button, Col, Form, Input, Row, Select, Switch, Typography } from 'antd';

export type TechAssistTargetType = 'email' | 'dingtalk_user' | 'dingtalk_group';

/** 表单本地结构。共享 ProjectAgentConfig 由别处维护，这里不改那份类型。 */
export interface TechAssistTargetForm {
  id?: string;
  type: TechAssistTargetType;
  address?: string;
  user_id?: string;
  webhook_url?: string;
  keyword?: string;
  sign_secret?: string;
  has_webhook?: boolean;
  has_sign_secret?: boolean;
  clear_webhook?: boolean;
  clear_sign_secret?: boolean;
}

const TYPE_OPTIONS = [
  { value: 'email', label: '邮箱' },
  { value: 'dingtalk_user', label: '钉钉个人' },
  { value: 'dingtalk_group', label: '钉钉群机器人' },
];

function blankSecret(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

/** 去掉回显标记和未改过的密钥。空 webhook / 加签不提交，避免把已保存的值写成空。 */
export function sanitizeTechAssistTargets(targets: TechAssistTargetForm[]): TechAssistTargetForm[] {
  return targets.map((raw) => {
    const type = raw.type ?? 'email';
    const item: TechAssistTargetForm = {
      id: blankSecret(raw.id) || undefined,
      type,
    };
    if (type === 'email') {
      item.address = blankSecret(raw.address);
      return item;
    }
    if (type === 'dingtalk_user') {
      item.user_id = blankSecret(raw.user_id);
      return item;
    }
    const keyword = blankSecret(raw.keyword);
    if (keyword) item.keyword = keyword;
    const webhook = blankSecret(raw.webhook_url);
    const sign = blankSecret(raw.sign_secret);
    if (raw.clear_webhook) item.clear_webhook = true;
    else if (webhook) item.webhook_url = webhook;
    if (raw.clear_sign_secret) item.clear_sign_secret = true;
    else if (sign) item.sign_secret = sign;
    return item;
  });
}

export function blankTechAssistTargetSecrets(targets: TechAssistTargetForm[]): TechAssistTargetForm[] {
  return targets.map((raw) => ({
    ...raw,
    webhook_url: undefined,
    sign_secret: undefined,
    clear_webhook: false,
    clear_sign_secret: false,
  }));
}

function secretExtra(stored: boolean, clear: boolean, kept: string, cleared: string): string {
  if (!stored) return '只写不回显';
  if (clear) return cleared;
  return kept;
}

export function TechAssistTargetsField() {
  const form = Form.useFormInstance();
  const targets = Form.useWatch(['notify_policy', 'tech_assist_targets'], { form, preserve: true }) as TechAssistTargetForm[] | undefined;
  const explicit = Array.isArray(targets);

  return (
    <Col span={24}>
      <Typography.Title level={5} style={{ marginTop: 4, marginBottom: 0 }}>
        技术协助定向接收人
      </Typography.Title>
      <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
        不设置时，技术协助继续走上方 Webhook 和通知邮箱。保存空列表会停用技术协助通知。Webhook 与加签密钥只写不回显，留空保留原值。
      </Typography.Paragraph>
      {!explicit ? (
        <Button
          icon={<PlusOutlined />}
          onClick={() => form.setFieldValue(['notify_policy', 'tech_assist_targets'], [{ type: 'email' }])}
        >
          指定接收人
        </Button>
      ) : (
        <Form.List name={['notify_policy', 'tech_assist_targets']}>
          {(fields, { add, remove }) => (
            <div>
              {fields.length === 0 ? (
                <Typography.Paragraph type="secondary">当前为空，保存后不再发送技术协助通知。</Typography.Paragraph>
              ) : null}
              {fields.map((field) => (
                <TargetRow key={field.key} fieldName={field.name} onRemove={() => remove(field.name)} />
              ))}
              <Button
                icon={<PlusOutlined />}
                onClick={() => add({ type: 'email' })}
                style={{ marginRight: 8 }}
              >
                添加接收人
              </Button>
            </div>
          )}
        </Form.List>
      )}
    </Col>
  );
}

function TargetRow({ fieldName, onRemove }: { fieldName: number; onRemove: () => void }) {
  const form = Form.useFormInstance();
  const base = ['notify_policy', 'tech_assist_targets', fieldName];
  const type = Form.useWatch([...base, 'type'], form) as TechAssistTargetType | undefined;
  const hasWebhook = Boolean(Form.useWatch([...base, 'has_webhook'], form));
  const hasSign = Boolean(Form.useWatch([...base, 'has_sign_secret'], form));
  const clearWebhook = Boolean(Form.useWatch([...base, 'clear_webhook'], form));
  const clearSign = Boolean(Form.useWatch([...base, 'clear_sign_secret'], form));

  return (
    <div
      style={{
        border: '1px solid var(--mendora-border, #f0f0f0)',
        borderRadius: 8,
        padding: '12px 12px 0',
        marginBottom: 12,
      }}
    >
      <Form.Item name={[fieldName, 'id']} hidden>
        <Input />
      </Form.Item>
      <Form.Item name={[fieldName, 'has_webhook']} hidden valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item name={[fieldName, 'has_sign_secret']} hidden valuePropName="checked">
        <Switch />
      </Form.Item>
      <Row gutter={12}>
        <Col xs={24} md={8}>
          <Form.Item name={[fieldName, 'type']} label="类型" rules={[{ required: true, message: '请选择类型' }]}>
            <Select options={TYPE_OPTIONS} />
          </Form.Item>
        </Col>
        {type !== 'dingtalk_user' && type !== 'dingtalk_group' ? (
          <Col xs={24} md={14}>
            <Form.Item
              name={[fieldName, 'address']}
              label="邮箱"
              rules={[
                { required: true, message: '请填写邮箱' },
                { type: 'email', message: '邮箱格式不正确' },
              ]}
            >
              <Input placeholder="dev@corp.com" />
            </Form.Item>
          </Col>
        ) : null}
        {type === 'dingtalk_user' ? (
          <Col xs={24} md={14}>
            <Form.Item name={[fieldName, 'user_id']} label="钉钉 userId" rules={[{ required: true, whitespace: true, message: '请填写 userId' }]}>
              <Input placeholder="钉钉用户 userId" />
            </Form.Item>
          </Col>
        ) : null}
        <Col xs={24} md={2} style={{ display: 'flex', alignItems: 'center' }}>
          <Button type="text" danger icon={<MinusCircleOutlined />} onClick={onRemove} aria-label="删除接收人" />
        </Col>
        {type === 'dingtalk_group' ? (
          <>
            <Col xs={24} md={12}>
              <Form.Item
                name={[fieldName, 'webhook_url']}
                label="群机器人 Webhook"
                extra={secretExtra(hasWebhook, clearWebhook, '已配置，留空保留原值', '保存后清除已有 Webhook')}
                rules={[
                  {
                    validator: (_, value) => {
                      if (hasWebhook || clearWebhook) return Promise.resolve();
                      if (blankSecret(value)) return Promise.resolve();
                      return Promise.reject(new Error('请填写 Webhook，或取消清除'));
                    },
                  },
                ]}
              >
                <Input.Password
                  autoComplete="new-password"
                  placeholder={hasWebhook ? '已配置，留空保留原值' : 'https://oapi.dingtalk.com/robot/send?access_token=...'}
                />
              </Form.Item>
            </Col>
            <Col xs={24} md={12}>
              <Form.Item
                name={[fieldName, 'sign_secret']}
                label="加签密钥"
                extra={secretExtra(hasSign, clearSign, '已配置，留空保留原值', '保存后清除已有加签密钥')}
              >
                <Input.Password autoComplete="new-password" placeholder={hasSign ? '已配置，留空保留原值' : 'SEC 开头的加签密钥，可留空'} />
              </Form.Item>
            </Col>
            <Col xs={24} md={12}>
              <Form.Item name={[fieldName, 'keyword']} label="自定义关键词">
                <Input placeholder="机器人安全设置里的关键词，可留空" />
              </Form.Item>
            </Col>
            {hasWebhook ? (
              <Col xs={12} md={6}>
                <Form.Item name={[fieldName, 'clear_webhook']} label="清除 Webhook" valuePropName="checked">
                  <Switch />
                </Form.Item>
              </Col>
            ) : null}
            {hasSign ? (
              <Col xs={12} md={6}>
                <Form.Item name={[fieldName, 'clear_sign_secret']} label="清除加签" valuePropName="checked">
                  <Switch />
                </Form.Item>
              </Col>
            ) : null}
          </>
        ) : null}
      </Row>
    </div>
  );
}
