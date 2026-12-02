import {
  DeleteOutlined,
  HistoryOutlined,
  ImportOutlined,
  InboxOutlined,
  PlusOutlined,
  RollbackOutlined,
  SaveOutlined,
  UnorderedListOutlined,
} from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Badge,
  Button,
  Collapse,
  Drawer,
  Empty,
  Flex,
  Form,
  Input,
  List,
  Modal,
  Popconfirm,
  Segmented,
  Select,
  Space,
  Spin,
  Tag,
  Tooltip,
  Tree,
  Typography,
  Upload,
  message,
} from 'antd';
import type { UploadFile } from 'antd';
import { useEffect, useMemo, useRef, useState } from 'react';
import type { CSSProperties, ReactNode } from 'react';
import ReactMarkdown from 'react-markdown';
import { useSearchParams } from 'react-router-dom';
import type { Components } from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { api } from '../../api/client';
import type { KBImportJob, KBImportStatus } from '../../types/domain';
import { CodeEditor } from '../CodeEditor';
import {
  KB_DOC_TYPES,
  buildKBTree,
  collectFolderKeys,
  kbTypeLabel,
  normalizeDocPath,
  stripFrontmatter,
} from './kbTreeUtils';

const { DirectoryTree } = Tree;

const mono = 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", monospace';

const IMPORT_STATUS: Record<KBImportStatus, { color: string; label: string }> = {
  queued: { color: 'default', label: '等待中' },
  running: { color: 'processing', label: '导入中' },
  completed: { color: 'success', label: '已完成' },
  failed: { color: 'error', label: '失败' },
};

type SearchHit = Awaited<ReturnType<typeof api.kbSearch>>['items'][number];
type KBDoc = Awaited<ReturnType<typeof api.kbTree>>['items'][number];
type SideMode = 'tree' | 'search';
type ViewMode = 'preview' | 'edit';

const EMPTY_DOCS: KBDoc[] = [];

function errorText(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback;
}

function confidenceView(value: string): { color: string; text: string } | null {
  if (value === 'high') return { color: 'green', text: '可信度高' };
  if (value === 'medium') return { color: 'gold', text: '可信度中' };
  if (value === 'low') return { color: 'default', text: '可信度低' };
  return value ? { color: 'default', text: value } : null;
}

function formatTime(value?: string): string {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString();
}

function presentHistory(message: string, author: string): { title: string; actor: string } {
  const reverted = message.match(/^Revert "(.+)"$/)?.[1];
  const body = reverted ?? message;
  const matched = body.match(/^kb\((?:delete\s+)?(.+)\):\s*(.*?)(?:\s+\[by\s+(.+)\])?$/);
  if (!matched) return { title: message, actor: author || '未知' };
  const reason = matched[2].trim();
  const reasonText = reason === 'web delete' ? '删除文档' : reason || '更新了文档';
  const actor = (matched[3] || author || '未知').replace(/^human:/, '');
  const title = reverted ? `回滚：${reasonText}（${matched[1]}）` : `${reasonText}（${matched[1]}）`;
  return { title, actor };
}

function yamlScalar(value: string): string {
  if (
    value === '' ||
    value !== value.trim() ||
    /^(?:true|false|null|yes|no|~)$/i.test(value) ||
    /^-?\d+(?:\.\d+)?$/.test(value) ||
    /[:#\n\r&*!|>%@`"'\\[\]{},?]/.test(value)
  ) {
    return JSON.stringify(value);
  }
  return value;
}

function today(): string {
  const date = new Date();
  const month = String(date.getMonth() + 1).padStart(2, '0');
  const day = String(date.getDate()).padStart(2, '0');
  return `${date.getFullYear()}-${month}-${day}`;
}

function buildInitialMarkdown(path: string, title: string, type: string): string {
  const base = path.slice(path.lastIndexOf('/') + 1).replace(/\.md$/i, '');
  const slug = base.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_|_$/g, '');
  const id = slug ? `kb_${slug}` : `kb_${Date.now().toString(36)}`;
  return `---
id: ${id}
type: ${type}
title: ${yamlScalar(title)}
status: active
confidence: medium
tags: []
updated_at: ${today()}
---

# ${title}

在这里写下内容。
`;
}

function block(style: CSSProperties, tag: 'h1' | 'h2' | 'h3' | 'p' | 'ul' | 'ol' | 'blockquote' | 'hr') {
  return function MarkdownBlock({ children }: { children?: ReactNode }) {
    if (tag === 'hr') return <hr style={style} />;
    if (tag === 'h1') return <h1 style={style}>{children}</h1>;
    if (tag === 'h2') return <h2 style={style}>{children}</h2>;
    if (tag === 'h3') return <h3 style={style}>{children}</h3>;
    if (tag === 'ul') return <ul style={style}>{children}</ul>;
    if (tag === 'ol') return <ol style={style}>{children}</ol>;
    if (tag === 'blockquote') return <blockquote style={style}>{children}</blockquote>;
    return <p style={style}>{children}</p>;
  };
}

const markdownComponents: Components = {
  h1: block({ fontSize: 22, lineHeight: 1.4, margin: '0 0 12px', fontWeight: 600 }, 'h1'),
  h2: block({ fontSize: 18, lineHeight: 1.45, margin: '20px 0 8px', fontWeight: 600 }, 'h2'),
  h3: block({ fontSize: 16, lineHeight: 1.5, margin: '16px 0 8px', fontWeight: 600 }, 'h3'),
  p: block({ margin: '0 0 12px', lineHeight: 1.75, overflowWrap: 'anywhere' }, 'p'),
  ul: block({ margin: '0 0 12px', paddingLeft: 22 }, 'ul'),
  ol: block({ margin: '0 0 12px', paddingLeft: 22 }, 'ol'),
  blockquote: block(
    {
      margin: '0 0 12px',
      padding: '4px 12px',
      borderLeft: '3px solid #d9d9d9',
      color: 'rgba(0, 0, 0, 0.65)',
    },
    'blockquote',
  ),
  hr: block({ border: 'none', borderTop: '1px solid #f0f0f0', margin: '16px 0' }, 'hr'),
  a: ({ href, children }) => (
    <a
      href={href}
      style={{ color: '#1677ff' }}
      target={href?.startsWith('http') ? '_blank' : undefined}
      rel={href?.startsWith('http') ? 'noreferrer' : undefined}
    >
      {children}
    </a>
  ),
  code: ({ className, children }) =>
    className ? (
      <code className={className} style={{ fontFamily: mono }}>
        {children}
      </code>
    ) : (
      <code
        style={{
          fontFamily: mono,
          fontSize: '0.92em',
          background: '#f5f5f5',
          padding: '1px 6px',
          borderRadius: 4,
        }}
      >
        {children}
      </code>
    ),
  pre: ({ children }) => (
    <pre
      style={{
        margin: '0 0 12px',
        padding: 12,
        overflow: 'auto',
        background: '#fafafa',
        border: '1px solid #f0f0f0',
        borderRadius: 8,
        fontFamily: mono,
        fontSize: 13,
        lineHeight: 1.6,
      }}
    >
      {children}
    </pre>
  ),
  table: ({ children }) => (
    <div style={{ overflowX: 'auto', marginBottom: 12 }}>
      <table style={{ borderCollapse: 'collapse', width: '100%' }}>{children}</table>
    </div>
  ),
  th: ({ children }) => (
    <th style={{ border: '1px solid #f0f0f0', padding: '8px 10px', background: '#fafafa', textAlign: 'left' }}>
      {children}
    </th>
  ),
  td: ({ children }) => (
    <td style={{ border: '1px solid #f0f0f0', padding: '8px 10px', verticalAlign: 'top' }}>{children}</td>
  ),
  img: ({ src, alt }) => <img src={src || undefined} alt={alt || ''} style={{ maxWidth: '100%', height: 'auto' }} />,
};

function DocPreview({ source }: { source: string }) {
  const body = stripFrontmatter(source);
  if (!body) {
    return <Typography.Text type="secondary">这篇文档还没有正文</Typography.Text>;
  }
  return (
    <div style={{ fontSize: 14, color: 'rgba(0, 0, 0, 0.88)' }}>
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownComponents}>
        {body}
      </ReactMarkdown>
    </div>
  );
}

function ImportJobList({
  jobs,
  onOpen,
}: {
  jobs: KBImportJob[];
  onOpen: (path: string) => void;
}) {
  return (
    <List
      dataSource={jobs}
      rowKey="id"
      locale={{ emptyText: '还没有导入记录' }}
      renderItem={(job) => {
        const status = IMPORT_STATUS[job.status] ?? { color: 'default', label: job.status };
        return (
          <List.Item style={{ alignItems: 'flex-start' }}>
            <Flex vertical gap={6} style={{ width: '100%' }}>
              <Flex justify="space-between" align="center" gap={8} wrap="wrap">
                <Space wrap>
                  <Tag color={status.color}>{status.label}</Tag>
                  <Typography.Text strong>{job.filename}</Typography.Text>
                </Space>
                <Typography.Text type="secondary">{formatTime(job.created_at)}</Typography.Text>
              </Flex>
              <Typography.Text type="secondary">
                {job.steps > 0 ? `第 ${job.steps} 步 · ` : ''}
                写入 {job.written_docs?.length ?? 0} 篇 · 未写入 {job.skipped_items?.length ?? 0} 个
                {(job.source_files?.length ?? 0) > 0 ? ` · 源文件 ${job.source_files?.length} 个` : ''}
              </Typography.Text>
              {job.summary && <Typography.Paragraph style={{ marginBottom: 0 }}>{job.summary}</Typography.Paragraph>}
              {job.error && (
                <Typography.Paragraph type="danger" style={{ marginBottom: 0 }}>
                  {job.error}
                </Typography.Paragraph>
              )}
              {job.warnings?.map((warning, index) => (
                <Typography.Paragraph key={`${job.id}-w-${index}`} type="warning" style={{ marginBottom: 0 }}>
                  {warning}
                </Typography.Paragraph>
              ))}
              {(job.written_docs?.length ?? 0) > 0 && (
                <Collapse
                  size="small"
                  ghost
                  items={[
                    {
                      key: 'written',
                      label: `查看写入的文档（${job.written_docs?.length ?? 0}）`,
                      children: (
                        <List
                          size="small"
                          dataSource={job.written_docs ?? []}
                          rowKey={(doc) => `${doc.op}:${doc.path}`}
                          renderItem={(doc) => (
                            <List.Item
                              style={{ cursor: 'pointer', paddingInline: 0 }}
                              onClick={() => onOpen(doc.path)}
                            >
                              <Space wrap>
                                <Tag color={doc.op === 'created' ? 'green' : 'blue'}>
                                  {doc.op === 'created' ? '新建' : '更新'}
                                </Tag>
                                <span>{doc.title || doc.path}</span>
                                <Typography.Text type="secondary">{doc.path}</Typography.Text>
                              </Space>
                            </List.Item>
                          )}
                        />
                      ),
                    },
                  ]}
                />
              )}
              {(job.skipped_items?.length ?? 0) > 0 && (
                <Collapse
                  size="small"
                  ghost
                  items={[
                    {
                      key: 'skipped',
                      label: `未写入的文件（${job.skipped_items?.length ?? 0}）`,
                      children: (
                        <List
                          size="small"
                          dataSource={job.skipped_items ?? []}
                          rowKey={(item) => `${item.source_path}:${item.reason}`}
                          renderItem={(item) => (
                            <List.Item style={{ paddingInline: 0 }}>
                              <Space wrap>
                                <Typography.Text>{item.source_path}</Typography.Text>
                                <Typography.Text type="secondary">{item.reason}</Typography.Text>
                              </Space>
                            </List.Item>
                          )}
                        />
                      ),
                    },
                  ]}
                />
              )}
            </Flex>
          </List.Item>
        );
      }}
    />
  );
}

export function ProjectKBPanel({ projectId }: { projectId: string }) {
  const qc = useQueryClient();
  const [sideMode, setSideMode] = useState<SideMode>('tree');
  const [viewMode, setViewMode] = useState<ViewMode>('preview');
  const [searchParams, setSearchParams] = useSearchParams();
  const [scopeProject, setScopeProject] = useState(projectId);
  const [treeFilter, setTreeFilter] = useState('');
  const [searchQuery, setSearchQuery] = useState('');
  const [searchHits, setSearchHits] = useState<SearchHit[]>([]);
  const [searched, setSearched] = useState(false);
  const [editorText, setEditorText] = useState('');
  const [editReason, setEditReason] = useState('');
  const [appliedKey, setAppliedKey] = useState('');
  const [reasonPath, setReasonPath] = useState<string | null>(null);
  const [createOpen, setCreateOpen] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [importOpen, setImportOpen] = useState(false);
  const [importRecordsOpen, setImportRecordsOpen] = useState(false);
  const [importFileList, setImportFileList] = useState<UploadFile[]>([]);
  const [importNote, setImportNote] = useState('');
  const [expandedKeys, setExpandedKeys] = useState<string[]>([]);
  const [createForm] = Form.useForm<{ path: string; title: string; type: string }>();
  const expandSig = useRef('');

  if (scopeProject !== projectId) {
    setScopeProject(projectId);
    setTreeFilter('');
    setSearchQuery('');
    setSearchHits([]);
    setSearched(false);
    setViewMode('preview');
    setEditReason('');
    setCreateOpen(false);
    setHistoryOpen(false);
    setImportOpen(false);
    setImportRecordsOpen(false);
    setImportFileList([]);
    setImportNote('');
  }

  const selectedPath = searchParams.get('doc');
  const selectPath = (path: string | null) => {
    const params = new URLSearchParams(searchParams);
    if (path) params.set('doc', path);
    else params.delete('doc');
    setSearchParams(params, { replace: true });
  };

  if (reasonPath !== selectedPath) {
    setReasonPath(selectedPath);
    setEditReason('');
  }

  const treeQuery = useQuery({
    queryKey: ['kb-tree', projectId],
    queryFn: () => api.kbTree(projectId),
    enabled: !!projectId,
  });
  const docs = treeQuery.data?.items ?? EMPTY_DOCS;
  const treeData = useMemo(() => buildKBTree(docs, treeFilter), [docs, treeFilter]);
  const treeSig = docs
    .map((doc) => doc.path)
    .slice()
    .sort()
    .join('\n');

  useEffect(() => {
    const sig = `${projectId}|${treeFilter}|${treeSig}`;
    if (expandSig.current === sig) return;
    expandSig.current = sig;
    setExpandedKeys(collectFolderKeys(treeData));
  }, [projectId, treeFilter, treeSig, treeData]);

  const fileQuery = useQuery({
    queryKey: ['kb-file', projectId, selectedPath],
    queryFn: () => api.kbRead(projectId, selectedPath || ''),
    enabled: !!projectId && !!selectedPath,
  });
  const current = fileQuery.data?.path === selectedPath ? fileQuery.data : undefined;
  const loadedKey = current ? `${projectId}\0${current.path}\0${current.content}` : '';
  if (current && loadedKey !== appliedKey) {
    setAppliedKey(loadedKey);
    setEditorText(current.content);
  }

  const historyQuery = useQuery({
    queryKey: ['kb-history', projectId],
    queryFn: () => api.kbHistory(projectId),
    enabled: historyOpen && !!projectId,
  });
  const importsQuery = useQuery({
    queryKey: ['kb-imports', projectId],
    queryFn: () => api.listKBImports(projectId),
    enabled: !!projectId,
    refetchInterval: (query) =>
      (query.state.data?.items ?? []).some((job) => job.status === 'queued' || job.status === 'running')
        ? 2500
        : false,
  });
  const importActive = (importsQuery.data?.items ?? []).some(
    (job) => job.status === 'queued' || job.status === 'running',
  );
  const importActiveRef = useRef(false);
  useEffect(() => {
    if (importActiveRef.current && !importActive) {
      qc.invalidateQueries({ queryKey: ['kb-tree', projectId] });
      qc.invalidateQueries({ queryKey: ['kb-history', projectId] });
      if (selectedPath) qc.invalidateQueries({ queryKey: ['kb-file', projectId, selectedPath] });
    }
    importActiveRef.current = importActive;
  }, [importActive, projectId, qc, selectedPath]);

  const docMeta = docs.find((doc) => doc.path === selectedPath);
  const searchHit = searchHits.find((hit) => hit.path === selectedPath);
  const docTitle = docMeta?.meta.title || searchHit?.title || '';
  const docType = docMeta?.meta.type || searchHit?.type || '';
  const docConfidence = docMeta?.meta.confidence || searchHit?.confidence || '';
  const confidence = confidenceView(docConfidence);
  const dirty = !!current && editorText !== current.content;

  const openDoc = (path: string) => {
    if (!path || path === selectedPath) return;
    const apply = () => selectPath(path);
    if (!dirty) {
      apply();
      return;
    }
    Modal.confirm({
      title: '放弃未保存的修改？',
      content: '当前文档有修改还没保存。',
      okText: '放弃修改',
      cancelText: '留在这里',
      okButtonProps: { danger: true },
      onOk: apply,
    });
  };

  const saveMut = useMutation({
    mutationFn: (vars: { path: string; content: string; reason: string }) =>
      api.kbWrite(projectId, vars.path, vars.content, vars.reason),
    onSuccess: () => {
      message.success('已保存');
      setEditReason('');
      qc.invalidateQueries({ queryKey: ['kb-tree', projectId] });
      qc.invalidateQueries({ queryKey: ['kb-file', projectId, selectedPath] });
      qc.invalidateQueries({ queryKey: ['kb-history', projectId] });
    },
    onError: (error: Error) => message.error(error.message),
  });

  const deleteMut = useMutation({
    mutationFn: (path: string) => api.kbDelete(projectId, path),
    onSuccess: () => {
      message.success('已删除');
      selectPath(null);
      setEditorText('');
      qc.invalidateQueries({ queryKey: ['kb-tree', projectId] });
      qc.invalidateQueries({ queryKey: ['kb-history', projectId] });
    },
    onError: (error: Error) => message.error(error.message),
  });

  const searchMut = useMutation({
    mutationFn: (query: string) => api.kbSearch(projectId, query),
    onSuccess: (res) => {
      setSearchHits(res.items);
      setSearched(true);
    },
    onError: (error: Error) => message.error(error.message),
  });

  const rollbackMut = useMutation({
    mutationFn: (commit: string) => api.kbRollback(projectId, commit),
    onSuccess: () => {
      message.success('已回滚');
      qc.invalidateQueries({ queryKey: ['kb-tree', projectId] });
      qc.invalidateQueries({ queryKey: ['kb-history', projectId] });
      if (selectedPath) qc.invalidateQueries({ queryKey: ['kb-file', projectId, selectedPath] });
    },
    onError: (error: Error) => message.error(error.message),
  });

  const createMut = useMutation({
    mutationFn: async (input: { path: string; title: string; type: string }) => {
      const path = normalizeDocPath(input.path);
      const content = buildInitialMarkdown(path, input.title.trim(), input.type);
      await api.kbWrite(projectId, path, content, '新建文档');
      return { path, content };
    },
    onSuccess: ({ path, content }) => {
      message.success('文档已创建');
      setCreateOpen(false);
      createForm.resetFields();
      selectPath(path);
      setEditorText(content);
      setAppliedKey(`${projectId}\0${path}\0${content}`);
      setViewMode('edit');
      setSideMode('tree');
      qc.invalidateQueries({ queryKey: ['kb-tree', projectId] });
      qc.invalidateQueries({ queryKey: ['kb-file', projectId, path] });
      qc.invalidateQueries({ queryKey: ['kb-history', projectId] });
    },
    onError: (error: Error) => message.error(error.message),
  });

  const importMut = useMutation({
    mutationFn: () => {
      const file = importFileList[0]?.originFileObj;
      if (!file) return Promise.reject(new Error('请先选择压缩包'));
      return api.kbImportZip(projectId, file, importNote.trim() || undefined);
    },
    onSuccess: () => {
      message.success('已开始后台导入，可在「导入记录」中查看进度');
      setImportFileList([]);
      setImportNote('');
      setImportOpen(false);
      setImportRecordsOpen(true);
      qc.invalidateQueries({ queryKey: ['kb-imports', projectId] });
    },
    onError: (error: Error) => message.error(error.message),
  });

  const submitCreate = (values: { path: string; title: string; type: string }) => {
    let path = '';
    try {
      path = normalizeDocPath(values.path);
    } catch (error) {
      message.error(errorText(error, '路径不正确'));
      return;
    }
    const run = () => createMut.mutate(values);
    const exists = docs.some((doc) => doc.path === path);
    if (exists || dirty) {
      Modal.confirm({
        title: exists ? '已有同路径文档' : '放弃未保存的修改？',
        content: exists
          ? dirty
            ? '继续会覆盖现有文档，当前未保存的修改也会丢掉。'
            : '继续会用新模板覆盖现有内容。'
          : '当前文档有修改还没保存。',
        okText: exists ? '覆盖' : '放弃修改',
        cancelText: '取消',
        okButtonProps: { danger: true },
        onOk: run,
      });
      return;
    }
    run();
  };

  const save = () => {
    if (!selectedPath || !current) return;
    saveMut.mutate({
      path: selectedPath,
      content: editorText,
      reason: editReason.trim() || '更新文档',
    });
  };

  const cancelEdit = () => {
    if (current) setEditorText(current.content);
    setEditReason('');
    setViewMode('preview');
  };

  return (
    <Flex gap={16} align="stretch">
      <Flex
        vertical
        gap={12}
        style={{
          width: 'clamp(240px, 26vw, 300px)',
          flex: '0 0 auto',
          minHeight: 560,
          padding: 12,
          border: '1px solid #f0f0f0',
          borderRadius: 8,
          background: '#fff',
        }}
      >
        <Flex justify="space-between" align="center" gap={8} wrap="wrap">
          <Segmented
            size="small"
            value={sideMode}
            onChange={(value) => setSideMode(value === 'search' ? 'search' : 'tree')}
            options={[
              { label: '目录', value: 'tree' },
              { label: '检索', value: 'search' },
            ]}
          />
          <Button size="small" type="primary" icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
            新建文档
          </Button>
        </Flex>

        {sideMode === 'tree' ? (
          <>
            <Input
              allowClear
              placeholder="过滤标题或路径"
              value={treeFilter}
              onChange={(event) => setTreeFilter(event.target.value)}
            />
            <div style={{ flex: 1, minHeight: 0, overflow: 'auto', maxHeight: 'calc(100vh - 280px)' }}>
              {treeQuery.isLoading ? (
                <div style={{ padding: 24, textAlign: 'center' }}>
                  <Spin />
                </div>
              ) : treeQuery.isError ? (
                <Alert type="error" showIcon message={errorText(treeQuery.error, '目录加载失败')} />
              ) : treeData.length === 0 ? (
                <Empty
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                  description={treeFilter.trim() ? '没有匹配的文档' : '还没有文档'}
                />
              ) : (
                <DirectoryTree
                  className="niuma-kb-tree"
                  virtual={false}
                  blockNode
                  treeData={treeData}
                  selectedKeys={selectedPath ? [selectedPath] : []}
                  expandedKeys={expandedKeys}
                  titleRender={(node) => (
                    <Tooltip title={String(node.title)} placement="right" mouseEnterDelay={0.2}>
                      <span className="niuma-kb-tree-label">{String(node.title)}</span>
                    </Tooltip>
                  )}
                  onExpand={(keys) => setExpandedKeys(keys.map(String))}
                  onSelect={(keys, info) => {
                    if (!info.node.isLeaf) return;
                    openDoc(String(keys[0] ?? info.node.key));
                  }}
                />
              )}
            </div>
          </>
        ) : (
          <Flex vertical gap={12} style={{ minHeight: 0 }}>
            <Input.Search
              allowClear
              placeholder="搜索文档内容，例如：导出失败"
              value={searchQuery}
              enterButton="检索"
              loading={searchMut.isPending}
              onChange={(event) => setSearchQuery(event.target.value)}
              onSearch={(value) => {
                const query = value.trim();
                if (!query) {
                  message.warning('请输入要检索的内容');
                  return;
                }
                searchMut.mutate(query);
              }}
            />
            <div style={{ overflow: 'auto', maxHeight: 'calc(100vh - 320px)' }}>
              <List
                size="small"
                dataSource={searchHits}
                rowKey="path"
                locale={{ emptyText: searched ? '没有找到相关文档' : '输入关键词，查找相关文档' }}
                renderItem={(hit) => (
                  <List.Item
                    onClick={() => openDoc(hit.path)}
                    style={{
                      cursor: 'pointer',
                      borderRadius: 6,
                      padding: 8,
                      background: hit.path === selectedPath ? '#e6f4ff' : undefined,
                    }}
                  >
                    <List.Item.Meta
                      title={
                        <Space wrap size={4}>
                          <span>{hit.title || hit.path}</span>
                          {hit.type && <Tag>{kbTypeLabel(hit.type)}</Tag>}
                        </Space>
                      }
                      description={
                        <Flex vertical gap={4}>
                          <Typography.Text type="secondary">{hit.path}</Typography.Text>
                          {hit.snippet && (
                            <Typography.Paragraph ellipsis={{ rows: 2 }} style={{ marginBottom: 0 }}>
                              {hit.snippet}
                            </Typography.Paragraph>
                          )}
                        </Flex>
                      }
                    />
                  </List.Item>
                )}
              />
            </div>
          </Flex>
        )}
      </Flex>

      <Flex
        vertical
        style={{
          flex: 1,
          minWidth: 0,
          minHeight: 560,
          border: '1px solid #f0f0f0',
          borderRadius: 8,
          background: '#fff',
        }}
      >
        <Flex vertical gap={8} style={{ padding: 12, borderBottom: '1px solid #f0f0f0' }}>
          <Flex justify="space-between" align="flex-start" gap={12} wrap="wrap">
            {/* A real flex-basis makes the toolbar wrap below the title on narrow screens instead of crushing it. */}
            <Flex vertical gap={4} style={{ minWidth: 0, flex: '1 1 240px' }}>
              <Typography.Text strong ellipsis>
                {selectedPath ? docTitle || selectedPath : '未选择文档'}
              </Typography.Text>
              {selectedPath && (
                <Typography.Text type="secondary" ellipsis style={{ fontSize: 12 }}>
                  {selectedPath}
                </Typography.Text>
              )}
              {selectedPath && (
                <Space size={4} wrap>
                  {docType && <Tag>{kbTypeLabel(docType)}</Tag>}
                  {confidence && <Tag color={confidence.color}>{confidence.text}</Tag>}
                  {docMeta?.meta.status === 'deprecated' && <Tag>已停用</Tag>}
                </Space>
              )}
            </Flex>
            <Space wrap>
              <Segmented
                size="small"
                disabled={!selectedPath}
                value={viewMode}
                onChange={(value) => setViewMode(value === 'edit' ? 'edit' : 'preview')}
                options={[
                  { label: '预览', value: 'preview' },
                  { label: '编辑', value: 'edit' },
                ]}
              />
              <Popconfirm
                title="确定删除这篇文档？"
                okText="删除"
                cancelText="取消"
                okButtonProps={{ danger: true }}
                disabled={!selectedPath}
                onConfirm={() => {
                  if (selectedPath) deleteMut.mutate(selectedPath);
                }}
              >
                <Button danger icon={<DeleteOutlined />} disabled={!selectedPath} loading={deleteMut.isPending}>
                  删除
                </Button>
              </Popconfirm>
              <Button icon={<HistoryOutlined />} onClick={() => setHistoryOpen(true)}>
                变更历史
              </Button>
              <Badge dot={importActive} status={importActive ? 'processing' : undefined}>
                <Button icon={<UnorderedListOutlined />} onClick={() => setImportRecordsOpen(true)}>
                  导入记录
                  {(importsQuery.data?.items?.length ?? 0) > 0 ? ` (${importsQuery.data?.items?.length})` : ''}
                </Button>
              </Badge>
              <Button icon={<ImportOutlined />} onClick={() => setImportOpen(true)}>
                导入压缩包
              </Button>
            </Space>
          </Flex>
        </Flex>

        <div style={{ padding: 16, overflow: 'auto', maxHeight: 'calc(100vh - 280px)' }}>
          {!selectedPath && (
            <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="从左侧选择一篇文档，或新建一篇" />
          )}
          {selectedPath && fileQuery.isLoading && (
            <div style={{ padding: 24, textAlign: 'center' }}>
              <Spin />
            </div>
          )}
          {selectedPath && fileQuery.isError && (
            <Alert type="error" showIcon message={errorText(fileQuery.error, '文档加载失败')} />
          )}
          {current && viewMode === 'preview' && <DocPreview source={editorText} />}
          {current && viewMode === 'edit' && (
            <Flex vertical gap={12}>
              <Typography.Text type="secondary">开头的说明信息会在预览中隐藏。</Typography.Text>
              <CodeEditor
                key={selectedPath}
                language="markdown"
                minHeight={420}
                value={editorText}
                onChange={setEditorText}
              />
              <Flex gap={8}>
                <Input
                  placeholder="修改说明，例如：补充处理办法"
                  value={editReason}
                  onChange={(event) => setEditReason(event.target.value)}
                  onPressEnter={save}
                />
                <Button disabled={saveMut.isPending} onClick={cancelEdit}>
                  取消
                </Button>
                <Button type="primary" icon={<SaveOutlined />} loading={saveMut.isPending} onClick={save}>
                  保存
                </Button>
              </Flex>
            </Flex>
          )}
        </div>
      </Flex>

      <Modal
        title="新建文档"
        open={createOpen}
        confirmLoading={createMut.isPending}
        okText="创建"
        cancelText="取消"
        destroyOnHidden
        onCancel={() => {
          setCreateOpen(false);
          createForm.resetFields();
        }}
        onOk={() => createForm.submit()}
      >
        <Form
          form={createForm}
          layout="vertical"
          initialValues={{ type: 'faq' }}
          onFinish={submitCreate}
        >
          <Form.Item
            name="path"
            label="文档路径"
            rules={[
              { required: true, whitespace: true, message: '请填写文档路径' },
              {
                validator: (_, value: string) => {
                  if (!value?.trim()) return Promise.resolve();
                  try {
                    normalizeDocPath(value);
                    return Promise.resolve();
                  } catch (error) {
                    return Promise.reject(error instanceof Error ? error : new Error('路径不正确'));
                  }
                },
              },
            ]}
          >
            <Input placeholder="faq/new-doc.md" />
          </Form.Item>
          <Form.Item name="title" label="标题" rules={[{ required: true, whitespace: true, message: '请填写标题' }]}>
            <Input placeholder="登录失败怎么办" />
          </Form.Item>
          <Form.Item name="type" label="分类" rules={[{ required: true, message: '请选择分类' }]}>
            <Select options={KB_DOC_TYPES.map((item) => ({ value: item.value, label: item.label }))} />
          </Form.Item>
        </Form>
      </Modal>

      <Drawer title="变更历史" open={historyOpen} width={480} onClose={() => setHistoryOpen(false)}>
        {historyQuery.isLoading ? (
          <div style={{ padding: 24, textAlign: 'center' }}>
            <Spin />
          </div>
        ) : historyQuery.isError ? (
          <Alert type="error" showIcon message={errorText(historyQuery.error, '变更历史加载失败')} />
        ) : (
          <List
            dataSource={historyQuery.data?.items ?? []}
            rowKey="commit"
            locale={{ emptyText: '还没有变更记录' }}
            renderItem={(item) => {
              const shown = presentHistory(item.message, item.author);
              return (
                <List.Item
                  actions={[
                    <Popconfirm
                      key={item.commit}
                      title="回滚这次变更？"
                      description="会撤销该次修改，文档恢复到变更前的内容。"
                      okText="回滚"
                      cancelText="取消"
                      onConfirm={() => rollbackMut.mutate(item.commit)}
                    >
                      <Button
                        size="small"
                        icon={<RollbackOutlined />}
                        loading={rollbackMut.isPending && rollbackMut.variables === item.commit}
                      >
                        回滚
                      </Button>
                    </Popconfirm>,
                  ]}
                >
                  <List.Item.Meta
                    title={shown.title}
                    description={`${shown.actor} · ${formatTime(item.date) || item.date}`}
                  />
                </List.Item>
              );
            }}
          />
        )}
      </Drawer>

      <Modal
        title="导入压缩包"
        open={importOpen}
        width={560}
        footer={null}
        destroyOnHidden
        onCancel={() => setImportOpen(false)}
      >
        <Flex vertical gap={16}>
          <Typography.Paragraph type="secondary" style={{ marginBottom: 0 }}>
            上传 .zip 压缩包后会在后台自动整理成知识库文档，关闭窗口不影响任务运行。
          </Typography.Paragraph>
          <Upload.Dragger
            accept=".zip,application/zip"
            maxCount={1}
            fileList={importFileList}
            beforeUpload={(file) => {
              if (!file.name.toLowerCase().endsWith('.zip')) {
                message.error('请上传 .zip 压缩包');
                return Upload.LIST_IGNORE;
              }
              return false;
            }}
            onChange={({ fileList }) => setImportFileList(fileList.slice(-1))}
          >
            <p className="ant-upload-drag-icon">
              <InboxOutlined />
            </p>
            <p className="ant-upload-text">点击或拖入 .zip 压缩包</p>
          </Upload.Dragger>
          <div>
            <Typography.Text type="secondary">补充说明（可选）</Typography.Text>
            <div style={{ marginTop: 8 }}>
              <CodeEditor
                minHeight={90}
                value={importNote}
                placeholder="例如：保留排查步骤，忽略过时内容。"
                onChange={setImportNote}
              />
            </div>
          </div>
          <Flex justify="space-between" align="center">
            <Button
              type="link"
              style={{ paddingInline: 0 }}
              onClick={() => {
                setImportOpen(false);
                setImportRecordsOpen(true);
              }}
            >
              查看导入记录
            </Button>
            <Button
              type="primary"
              loading={importMut.isPending}
              disabled={importFileList.length === 0}
              onClick={() => importMut.mutate()}
            >
              开始导入
            </Button>
          </Flex>
        </Flex>
      </Modal>

      <Drawer
        title="导入记录"
        open={importRecordsOpen}
        width={560}
        onClose={() => setImportRecordsOpen(false)}
      >
        <ImportJobList
          jobs={importsQuery.data?.items ?? []}
          onOpen={(path) => {
            setImportRecordsOpen(false);
            openDoc(path);
          }}
        />
      </Drawer>
    </Flex>
  );
}
