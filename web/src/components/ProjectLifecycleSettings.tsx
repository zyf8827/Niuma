import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Button, Card, Form, Input, Modal, Space, Typography, message } from 'antd';
import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import type { Project } from '../types/domain';

export function ProjectLifecycleSettings({ project }: { project: Project }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [nameDraft, setNameDraft] = useState<string>();
  const [confirmation, setConfirmation] = useState<string>();
  const expected = `${project.key}/${project.name}`;
  const name = nameDraft ?? project.name;
  const rename = useMutation({
    mutationFn: (nextName: string) => api.renameProject(project.id, nextName),
    onSuccess: async () => {
      await Promise.all([
        qc.invalidateQueries({ queryKey: ['project', project.id] }),
        qc.invalidateQueries({ queryKey: ['projects'] }),
        qc.invalidateQueries({ queryKey: ['agent-runtime'] }),
      ]);
      setNameDraft(undefined);
      message.success('项目名称已更新');
    },
    onError: (error: Error) => message.error(error.message),
  });
  const remove = useMutation({
    mutationFn: (value: string) => api.deleteProject(project.id, value),
    onSuccess: () => {
      navigate('/projects', { replace: true });
      for (const resource of ['projects', 'project', 'tickets', 'ticket', 'project-tickets', 'agent-runtime']) {
        void qc.invalidateQueries({ queryKey: [resource] });
      }
      message.success('项目已删除');
    },
    onError: (error: Error) => {
      message.error(error.message);
      void qc.invalidateQueries({ queryKey: ['project', project.id] });
    },
  });

  return (
    <Space direction="vertical" size="large" style={{ width: '100%' }}>
      <Card title="项目名称">
        <Form layout="vertical" onFinish={() => {
          if (name.trim() && name.trim() !== project.name && !rename.isPending) {
            rename.mutate(name.trim());
          }
        }}>
          <Form.Item label="项目名称" htmlFor="project-display-name">
            <Input id="project-display-name" value={name} onChange={(event) => setNameDraft(event.target.value)} disabled={rename.isPending} />
          </Form.Item>
          <Button type="primary" htmlType="submit" loading={rename.isPending} disabled={!name.trim() || name.trim() === project.name}>
            保存名称
          </Button>
        </Form>
      </Card>

      <Card title="危险操作" style={{ borderColor: '#ffccc7' }}>
        <Typography.Paragraph>删除项目将永久移除工单、IM 接入、Agent 运行记录和项目配置。磁盘上的知识库和记忆文件会保留，项目代号无法复用。</Typography.Paragraph>
        <Button danger disabled={rename.isPending} onClick={() => setConfirmation('')}>删除项目</Button>
      </Card>
      <Modal
        open={confirmation !== undefined}
        title="确认删除项目"
        okText="永久删除项目"
        okButtonProps={{ danger: true, disabled: confirmation !== expected }}
        cancelButtonProps={{ disabled: remove.isPending }}
        confirmLoading={remove.isPending}
        closable={!remove.isPending}
        maskClosable={false}
        onCancel={() => { if (!remove.isPending) setConfirmation(undefined); }}
        onOk={() => { if (confirmation === expected && !remove.isPending) remove.mutate(confirmation); }}
      >
        <Typography.Paragraph>此操作无法撤销。请完整输入 <Typography.Text code>{expected}</Typography.Text> 确认。</Typography.Paragraph>
        <Input aria-label="项目删除确认文本" autoComplete="off" value={confirmation ?? ''} onChange={(event) => setConfirmation(event.target.value)} disabled={remove.isPending} />
      </Modal>
    </Space>
  );
}
