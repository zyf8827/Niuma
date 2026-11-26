import { BookOutlined, ImportOutlined, RollbackOutlined, SearchOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Button, Card, Col, Input, List, Popconfirm, Row, Select, Space, Tabs, Tag, Typography, message } from 'antd';
import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { api } from '../api/client';

export function KnowledgePage() {
  const qc = useQueryClient();
  const { data: prjData } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const projects = prjData?.items ?? [];
  const [projectId, setProjectId] = useState('');
  const activeProjectId = projectId || projects[0]?.id || '';

  const { data: treeData } = useQuery({
    queryKey: ['kb-tree', activeProjectId],
    queryFn: () => api.kbTree(activeProjectId),
    enabled: !!activeProjectId,
  });
  const { data: histData } = useQuery({
    queryKey: ['kb-history', activeProjectId],
    queryFn: () => api.kbHistory(activeProjectId),
    enabled: !!activeProjectId,
  });

  const docs = treeData?.items ?? [];
  const [selectedPath, setSelectedPath] = useState('');
  const activePath = selectedPath || docs[0]?.path || '';

  const { data: fileData } = useQuery({
    queryKey: ['kb-file', activeProjectId, activePath],
    queryFn: () => api.kbRead(activeProjectId, activePath),
    enabled: !!activeProjectId && !!activePath,
  });

  const [editorText, setEditorText] = useState('');
  const [editReason, setEditReason] = useState('');
  const [searchQuery, setSearchQuery] = useState('');
  const [searchHits, setSearchHits] = useState<
    Array<{ path: string; title: string; type: string; snippet: string; score: number; confidence: string }>
  >([]);

  useEffect(() => {
    if (fileData) setEditorText(fileData.content);
  }, [fileData]);

  const saveMut = useMutation({
    mutationFn: () => api.kbWrite(activeProjectId, activePath, editorText, editReason || 'Web 编辑知识条目'),
    onSuccess: (res) => {
      message.success(`已保存并提交 Git (${res.git_commit})`);
      setEditReason('');
      qc.invalidateQueries({ queryKey: ['kb-tree', activeProjectId] });
      qc.invalidateQueries({ queryKey: ['kb-history', activeProjectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const searchMut = useMutation({
    mutationFn: () => api.kbSearch(activeProjectId, searchQuery),
    onSuccess: (res) => setSearchHits(res.items),
  });

  const rollbackMut = useMutation({
    mutationFn: (commit: string) => api.kbRollback(activeProjectId, commit),
    onSuccess: (res) => {
      message.success(`已回滚提交 ${res.rolled_back} → ${res.new_commit}`);
      qc.invalidateQueries({ queryKey: ['kb-tree', activeProjectId] });
      qc.invalidateQueries({ queryKey: ['kb-file', activeProjectId, activePath] });
      qc.invalidateQueries({ queryKey: ['kb-history', activeProjectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Card size="small">
        <Row justify="space-between" align="middle">
          <Col>
            <Space>
              <BookOutlined />
              <Typography.Text strong>公共知识库（Markdown Git 事实源 + RRF 混合检索）</Typography.Text>
              <Select
                style={{ width: 260 }}
                value={activeProjectId}
                onChange={(v) => {
                  setProjectId(v);
                  setSelectedPath('');
                }}
                options={projects.map((p) => ({ value: p.id, label: `${p.key} · ${p.name}` }))}
              />
            </Space>
          </Col>
          <Col>
            <Link to="/projects">
              <Button icon={<ImportOutlined />}>在 Project 中智能导入知识库 (.zip)</Button>
            </Link>
          </Col>
        </Row>
      </Card>

      <Tabs
        items={[
          {
            key: 'browse',
            label: '条目浏览与编辑',
            children: (
              <Row gutter={16}>
                <Col span={7}>
                  <Card title={`文档目录 (${docs.length})`}>
                    <List
                      size="small"
                      dataSource={docs}
                      renderItem={(d) => (
                        <List.Item
                          onClick={() => setSelectedPath(d.path)}
                          style={{
                            cursor: 'pointer',
                            padding: 8,
                            borderRadius: 6,
                            background: d.path === activePath ? '#e6f4ff' : undefined,
                          }}
                        >
                          <List.Item.Meta
                            title={
                              <Space wrap>
                                <span>{d.meta.title}</span>
                                <Tag>{d.meta.type}</Tag>
                                <Tag color={d.meta.confidence === 'high' ? 'green' : 'gold'}>{d.meta.confidence}</Tag>
                              </Space>
                            }
                            description={<code>{d.path}</code>}
                          />
                        </List.Item>
                      )}
                    />
                  </Card>
                </Col>
                <Col span={17}>
                  <Card title={activePath || '选择一篇文档'}>
                    <Space direction="vertical" style={{ width: '100%' }} size={12}>
                      <Input.TextArea
                        rows={16}
                        style={{ fontFamily: 'monospace', fontSize: 13 }}
                        value={editorText}
                        onChange={(e) => setEditorText(e.target.value)}
                      />
                      <Row gutter={12}>
                        <Col flex="auto">
                          <Input
                            placeholder="修改说明（将写入 Git commit）"
                            value={editReason}
                            onChange={(e) => setEditReason(e.target.value)}
                          />
                        </Col>
                        <Col>
                          <Button type="primary" disabled={!activePath} loading={saveMut.isPending} onClick={() => saveMut.mutate()}>
                            保存并提交 Git
                          </Button>
                        </Col>
                      </Row>
                    </Space>
                  </Card>
                </Col>
              </Row>
            ),
          },
          {
            key: 'search',
            label: '检索测试台',
            children: (
              <Card>
                <Space direction="vertical" style={{ width: '100%' }} size={16}>
                  <Input.Search
                    enterButton={<><SearchOutlined /> 测试检索</>}
                    placeholder="输入现场问题现象或关键词，例如：订单导出系统繁忙"
                    value={searchQuery}
                    onChange={(e) => setSearchQuery(e.target.value)}
                    onSearch={() => searchMut.mutate()}
                    loading={searchMut.isPending}
                  />
                  <List
                    dataSource={searchHits}
                    locale={{ emptyText: '输入关键词后点击“测试检索”查看召回结果与 RRF 分数' }}
                    renderItem={(h) => (
                      <List.Item>
                        <List.Item.Meta
                          title={
                            <Space>
                              <Typography.Text strong>{h.title}</Typography.Text>
                              <Tag>{h.type}</Tag>
                              <Tag color="blue">RRF: {h.score}</Tag>
                              <Tag color={h.confidence === 'high' ? 'green' : 'gold'}>{h.confidence}</Tag>
                            </Space>
                          }
                          description={
                            <>
                              <div><code>{h.path}</code></div>
                              <div style={{ marginTop: 4 }}>{h.snippet}</div>
                            </>
                          }
                        />
                      </List.Item>
                    )}
                  />
                </Space>
              </Card>
            ),
          },
          {
            key: 'history',
            label: 'Git 变更历史与回滚',
            children: (
              <Card>
                <List
                  dataSource={histData?.items ?? []}
                  renderItem={(h) => (
                    <List.Item
                      actions={[
                        <Popconfirm
                          key="rb"
                          title={`确定使用 git revert 回滚提交 ${h.commit} 吗？`}
                          onConfirm={() => rollbackMut.mutate(h.commit)}
                        >
                          <Button size="small" icon={<RollbackOutlined />}>
                            回滚此提交
                          </Button>
                        </Popconfirm>,
                      ]}
                    >
                      <List.Item.Meta
                        title={
                          <Space>
                            <Tag>{h.commit}</Tag>
                            <span>{h.message}</span>
                          </Space>
                        }
                        description={`${h.author} · ${h.date}`}
                      />
                    </List.Item>
                  )}
                />
              </Card>
            ),
          },
        ]}
      />
    </Space>
  );
}
