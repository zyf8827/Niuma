import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Alert, Button, Form, Input, Modal, Switch, message } from 'antd';
import { useEffect, useState } from 'react';
import { api } from '../api/client';
import type { LDAPSettings } from '../types/domain';

type LDAPForm = Omit<LDAPSettings, 'has_bind_password'> & { bind_password?: string };

export function LDAPSettingsButton() {
  const [open, setOpen] = useState(false);
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [form] = Form.useForm<LDAPForm>();
  const qc = useQueryClient();
  const { data, isLoading, error } = useQuery({
    queryKey: ['ldap-settings'],
    queryFn: api.getLDAPSettings,
    enabled: open,
  });

  useEffect(() => {
    if (open && data) form.setFieldsValue({ ...data, bind_password: '' });
  }, [open, data, form]);

  async function save(values: LDAPForm) {
    setSaving(true);
    try {
      const updated = await api.updateLDAPSettings(values);
      qc.setQueryData(['ldap-settings'], updated);
      qc.invalidateQueries({ queryKey: ['login-options'] });
      form.resetFields();
      setOpen(false);
      message.success('LDAP 设置已保存并生效');
    } catch (e) {
      message.error(e instanceof Error ? e.message : 'LDAP 设置保存失败');
    } finally {
      setSaving(false);
    }
  }

  async function test() {
    setTesting(true);
    try {
      await api.testLDAPSettings(form.getFieldsValue());
      message.success('LDAP 连接、服务账号绑定和 Base DN 检查通过');
    } catch (e) {
      message.error(e instanceof Error ? e.message : 'LDAP 测试失败');
    } finally {
      setTesting(false);
    }
  }

  return (
    <>
      <Button onClick={() => setOpen(true)}>LDAP 登录</Button>
      <Modal
        title="LDAP 登录"
        open={open}
        loading={isLoading}
        okText="保存"
        okButtonProps={{ disabled: !data || testing }}
        footer={(_, { CancelBtn, OkBtn }) => (
          <>
            <Button onClick={test} loading={testing} disabled={!data || saving}>测试连接</Button>
            <CancelBtn />
            <OkBtn />
          </>
        )}
        confirmLoading={saving}
        onOk={() => form.submit()}
        onCancel={() => {
          form.resetFields();
          setOpen(false);
        }}
      >
        {error && <Alert type="error" message="无法读取 LDAP 设置" />}
        <Form form={form} layout="vertical" onFinish={save}>
          <Form.Item name="enabled" label="启用 LDAP" valuePropName="checked"><Switch /></Form.Item>
          <Form.Item name="url" label="LDAP 地址" extra="ldap:// 默认使用 StartTLS，ldaps:// 使用 TLS">
            <Input placeholder="ldaps://ldap.example.internal:636" />
          </Form.Item>
          <Form.Item name="allow_plaintext" label="允许明文 LDAP" valuePropName="checked"
            extra="仅适用于 ldap://。开启后，服务账号和登录用户的密码会在网络上明文传输。">
            <Switch />
          </Form.Item>
          <Form.Item name="base_dn" label="搜索 Base DN"><Input /></Form.Item>
          <Form.Item name="user_attribute" label="登录属性" extra="OpenLDAP 通常用 uid，Active Directory 通常用 sAMAccountName">
            <Input />
          </Form.Item>
          <Form.Item name="bind_dn" label="绑定账号 DN"><Input /></Form.Item>
          <Form.Item name="bind_password" label="绑定密码" extra={data?.has_bind_password ? '地址、绑定账号和加密方式均未变时，留空保留原密码' : undefined}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Alert type="info" message="保存后立即生效，并写入数据目录的 system_config.yaml。重启后优先使用这里保存的设置，其次是启动 YAML 和环境变量。" />
        </Form>
      </Modal>
    </>
  );
}
