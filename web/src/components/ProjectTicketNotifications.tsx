import { SaveOutlined } from '@ant-design/icons';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Button, Card, Col, Form, Input, Row, Typography, message } from 'antd';
import { useEffect } from 'react';
import { api } from '../api/client';
import type { Project, ProjectAgentConfig } from '../types/domain';

type NotificationFields = Pick<ProjectAgentConfig['notify_policy'],
  'ticket_event_emails' | 'ticket_event_webhook_url' | 'ticket_event_sign_secret' | 'ticket_event_keyword'>;

export function ProjectTicketNotifications({ project, readOnly }: { project: Project; readOnly: boolean }) {
  const [form] = Form.useForm<NotificationFields>();
  const qc = useQueryClient();
  const policy = project.agent_config.notify_policy;

  useEffect(() => {
    form.setFieldsValue({
      ticket_event_emails: policy.ticket_event_emails ?? '',
      ticket_event_keyword: policy.ticket_event_keyword ?? '',
      ticket_event_webhook_url: policy.ticket_event_webhook_url ?? '',
      ticket_event_sign_secret: policy.ticket_event_sign_secret ?? '',
    });
  }, [form, policy.ticket_event_emails, policy.ticket_event_keyword, policy.ticket_event_webhook_url, policy.ticket_event_sign_secret]);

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
          // 后端以显式空字符串表示清除，省略字段则保留原值，因此空输入必须传 ''。
          ticket_event_webhook_url: values.ticket_event_webhook_url?.trim() ?? '',
          ticket_event_sign_secret: values.ticket_event_sign_secret?.trim() ?? '',
        },
      });
    },
    onSuccess: async () => {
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
        Web 或 IM 建单、Agent 申请转人工时发送。邮件和钉钉群机器人可以同时配置，清空输入框并保存即停用对应渠道。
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
              extra="在钉钉群添加自定义机器人后填写。">
              <Input.Password autoComplete="new-password" placeholder="https://oapi.dingtalk.com/robot/send?access_token=..." />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="ticket_event_keyword" label="钉钉安全关键字"
              extra="机器人启用自定义关键字校验时填写。">
              <Input maxLength={128} />
            </Form.Item>
          </Col>
          <Col xs={24} md={12}>
            <Form.Item name="ticket_event_sign_secret" label="钉钉加签密钥"
              extra="机器人启用加签时填写。">
              <Input.Password autoComplete="new-password" placeholder="SEC 开头的加签密钥" />
            </Form.Item>
          </Col>
        </Row>
      </Form>
    </Card>
  );
}
