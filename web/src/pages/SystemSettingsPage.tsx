import { CheckCircleOutlined, CloseCircleOutlined, SafetyCertificateOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Alert, Button, Card, Col, Descriptions, Form, Input, Row, Select, Space, Tag, message } from 'antd';
import { useEffect, useState } from 'react';
import { api } from '../api/client';
import type { SandboxCheckReport } from '../types/domain';

export function SystemSettingsPage() {
  const qc = useQueryClient();
  const { data } = useQuery({ queryKey: ['system-defaults'], queryFn: api.getSystemDefaults });
  const [form] = Form.useForm();
  const [checkReport, setCheckReport] = useState<SandboxCheckReport | null>(null);

  useEffect(() => {
    if (data) {
      form.setFieldsValue({
        default_model_profile: data.llm.default_model_profile,
        dispatcher_default: data.llm.role_default_profiles?.dispatcher ?? '',
        ticket_default: data.llm.role_default_profiles?.ticket ?? '',
        curator_default: data.llm.role_default_profiles?.curator ?? '',
        default_sandbox_image: data.sandbox.default_image,
        run_as: data.sandbox.run_as,
      });
    }
  }, [data, form]);

  const saveMut = useMutation({
    mutationFn: (vals: Record<string, string>) =>
      api.updateSystemDefaults({
        default_model_profile: vals.default_model_profile,
        role_default_profiles: {
          dispatcher: vals.dispatcher_default,
          ticket: vals.ticket_default,
          curator: vals.curator_default,
        },
        default_sandbox_image: vals.default_sandbox_image,
        run_as: vals.run_as,
      }),
    onSuccess: () => {
      message.success('系统全局配置已更新');
      qc.invalidateQueries({ queryKey: ['system-defaults'] });
    },
  });

  const checkMut = useMutation({
    mutationFn: () => api.checkSandbox(form.getFieldValue('default_sandbox_image')),
    onSuccess: (rep) => setCheckReport(rep),
    onError: (e: Error) => message.error(e.message),
  });

  const profileOpts = Object.entries(data?.llm.model_profiles ?? {}).map(([k, v]) => ({
    value: k,
    label: `${k} (${v.provider} / ${v.model})`,
  }));
  const optionalProfileOpts = [{ value: '', label: '继承全局默认 LLM' }, ...profileOpts];

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Card title="全局默认 LLM 与角色默认配置">
        <Form form={form} layout="vertical" onFinish={(v) => saveMut.mutate(v)}>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item name="default_model_profile" label="全局统一默认 LLM">
                <Select options={profileOpts} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="dispatcher_default" label="调度 Agent 系统默认">
                <Select options={optionalProfileOpts} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="ticket_default" label="工单 Agent 系统默认">
                <Select options={optionalProfileOpts} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="curator_default" label="总结 Agent 系统默认">
                <Select options={optionalProfileOpts} />
              </Form.Item>
            </Col>
          </Row>

          <Card size="small" title="默认执行沙箱镜像（预装离线全能运行环境）" style={{ marginBottom: 16 }}>
            <Row gutter={16}>
              <Col span={12}>
                <Form.Item name="default_sandbox_image" label="执行镜像标签">
                  <Input placeholder="mendora-agent-runtime:3.12" />
                </Form.Item>
              </Col>
              <Col span={12}>
                <Form.Item name="run_as" label="非 root 运行身份 (UID:GID)">
                  <Input placeholder="10001:10001" />
                </Form.Item>
              </Col>
            </Row>
            <Space>
              <Button icon={<SafetyCertificateOutlined />} loading={checkMut.isPending} onClick={() => checkMut.mutate()}>
                检查执行环境
              </Button>
              <Button type="primary" htmlType="submit" loading={saveMut.isPending}>
                保存系统设置
              </Button>
            </Space>
          </Card>
        </Form>

        {checkReport && (
          <Alert
            type={checkReport.error ? 'warning' : 'success'}
            showIcon
            icon={checkReport.error ? <CloseCircleOutlined /> : <CheckCircleOutlined />}
            message={checkReport.error ? `环境自检未通过：${checkReport.error}` : '沙箱执行环境自检通过'}
            description={
              <Descriptions size="small" column={2} style={{ marginTop: 8 }}>
                <Descriptions.Item label="Docker">{checkReport.docker_ok ? <Tag color="green">可用</Tag> : <Tag color="red">不可用</Tag>}</Descriptions.Item>
                <Descriptions.Item label="本地镜像">{checkReport.image_exists ? <Tag color="green">已就绪</Tag> : <Tag color="orange">未构建/未导入</Tag>}</Descriptions.Item>
                {Object.entries(checkReport.tools ?? {}).map(([k, v]) => (
                  <Descriptions.Item key={k} label={k}>
                    <code>{v}</code>
                  </Descriptions.Item>
                ))}
              </Descriptions>
            }
          />
        )}
      </Card>
    </Space>
  );
}
