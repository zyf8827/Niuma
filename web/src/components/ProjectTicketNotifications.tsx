import { SaveOutlined } from '@ant-design/icons';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Button, Card, Col, Form, Input, Row, Switch, Typography, message } from 'antd';
import { useEffect, useState } from 'react';
import { api } from '../api/client';
import type { Project, ProjectAgentConfig } from '../types/domain';

type NotificationFields = Pick<ProjectAgentConfig['notify_policy'],
  'ticket_event_emails' | 'ticket_event_webhook_url' | 'ticket_event_sign_secret' | 'ticket_event_keyword'>;

export function ProjectTicketNotifications({ project, readOnly }: { project: Project; readOnly: boolean }) {
  const [form] = Form.useForm<NotificationFields>();
  const [clearTicketWebhook, setClearTicketWebhook] = useState(false);
  const [clearTicketSignSecret, setClearTicketSignSecret] = useState(false);
  const qc = useQueryClient();
  const policy = project.agent_config.notify_policy;

  useEffect(() => {
    form.setFieldsValue({
      ticket_event_emails: policy.ticket_event_emails ?? '',
      ticket_event_keyword: policy.ticket_event_keyword ?? '',
    });
  }, [form, policy.ticket_event_emails, policy.ticket_event_keyword]);

  const save = useMutation({
    mutationFn: async (values: NotificationFields) => {
      const { project: latest } = await api.getProject(project.id);
      const cfg = latest.agent_config;
      return api.updateAgentConfig(project.id, {
        ...cfg,
        notify_policy: {
          ...cfg.notify_policy,
          tech_assist_targets: undefined,
          ticket_event_emails: values.ticket_event_emails ?? '',
          ticket_event_keyword: values.ticket_event_keyword ?? '',
          ticket_event_webhook_url: clearTicketWebhook ? '' : values.ticket_event_webhook_url?.trim() || undefined,
          ticket_event_sign_secret: clearTicketWebhook || clearTicketSignSecret
            ? ''
            : values.ticket_event_sign_secret?.trim() || undefined,
        },
      });
    },
    onSuccess: async () => {
      form.setFieldsValue({ ticket_event_webhook_url: '', ticket_event_sign_secret: '' });
      setClearTicketWebhook(false);
      setClearTicketSignSecret(false);
      message.success('工单通知已保存');
      await qc.invalidateQueries({ queryKey: ['project', project.id] });
    },
    onError: (error: Error) => message.error(error.message),
  });

  return (
    <Card title="工单通知" extra={!readOnly && (
      <Button type="primary" icon={<SaveOutlined />} loading={save.isPending} onClick={() => form.submit()}>
        保存工单通知
      </Button>
    )}>
      <Typography.Paragraph type="secondary">
        Web 或 IM 建单、Agent 申请转人工时发送。邮件和钉钉群机器人可以同时配置。
      </Typography.Paragraph>
      <Form form={form} layout="vertical" disabled={readOnly || save.isPending}
        onFinish={(values) => { if (!readOnly && !save.isPending) save.mutate(values); }}>
        <Row gutter={16}>
          <Col xs={24} md={12}>
            <Form.Item name="ticket_event_emails" label="通知收件人"
              extra="使用系统 SMTP。多个邮箱用逗号分隔，留空停发。">
              <Input placeholder="support@corp.com, lead@corp.com" />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="ticket_event_webhook_url" label="钉钉群机器人 Webhook"
              extra={policy.has_ticket_event_webhook ? '已配置，留空保留。' : '在钉钉群添加自定义机器人后填写。'}>
              <Input.Password autoComplete="new-password" disabled={clearTicketWebhook || undefined} />
            </Form.Item>
            {policy.has_ticket_event_webhook && (
              <Form.Item label="移除钉钉群机器人">
                <Switch aria-label="移除钉钉群机器人" checked={clearTicketWebhook} onChange={setClearTicketWebhook} />
              </Form.Item>
            )}
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="ticket_event_keyword" label="钉钉安全关键字"
              extra="机器人启用自定义关键字校验时填写。">
              <Input maxLength={128} disabled={clearTicketWebhook || undefined} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="ticket_event_sign_secret" label="钉钉加签密钥"
              extra={policy.has_ticket_event_sign_secret ? '已配置，留空保留。' : '机器人启用加签时填写。'}>
              <Input.Password autoComplete="new-password" disabled={clearTicketWebhook || clearTicketSignSecret || undefined} />
            </Form.Item>
            {policy.has_ticket_event_sign_secret && (
              <Form.Item label="清除钉钉加签密钥">
                <Switch aria-label="清除钉钉加签密钥" checked={clearTicketSignSecret} disabled={clearTicketWebhook || undefined} onChange={setClearTicketSignSecret} />
              </Form.Item>
            )}
          </Col>
        </Row>
      </Form>
    </Card>
  );
}
