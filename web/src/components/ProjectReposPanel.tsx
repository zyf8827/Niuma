import { useMutation, useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query';
import { EditOutlined } from '@ant-design/icons';
import { Link } from 'react-router-dom';
import {
  Alert,
  Button,
  Card,
  Checkbox,
  Form,
  Input,
  Modal,
  Popconfirm,
  Radio,
  Select,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import type { DefaultOptionType } from 'antd/es/select';
import { useState, type CSSProperties, type ReactNode } from 'react';
import { api } from '../api/client';
import { projectSectionPath } from '../layouts/projectSections';
import type {
  ProjectRepo,
  ProjectRepoInput,
  ProjectVersion,
  RepoAuthType,
  RepoBranch,
  RepoBranchList,
  RepoBranchQuery,
} from '../types/domain';

const AUTH_LABEL: Record<RepoAuthType, string> = {
  none: '无需认证',
  http_basic: '账号密码',
  token: '访问令牌',
};

const clipLine: CSSProperties = { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' };
const branchFont: CSSProperties = { fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace', fontSize: 12 };
// A branch and what is known about it sit on one line, the way git and the forges list them.
const branchOptionLine: CSSProperties = { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 16 };
const branchOptionNote: CSSProperties = { flex: 'none', fontSize: 12 };
// The option list sizes itself to its content, so a name is capped to keep one long branch from
// stretching the dropdown wider than the form.
const branchOptionName: CSSProperties = { ...clipLine, ...branchFont, maxWidth: 420 };

function formatSyncClock(value: string, withYear = false, withSeconds = false): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString('zh-CN', {
    ...(withYear ? { year: 'numeric' } : {}),
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    ...(withSeconds ? { second: '2-digit' } : {}),
    hourCycle: 'h23',
  });
}

// Age of the last sync, coarse enough to read at a glance; the exact time sits in the tooltip.
function formatRelativeTime(value: string): string {
  const diff = Date.now() - new Date(value).getTime();
  if (diff < 60_000) return '刚刚';
  if (diff < 3_600_000) return `${Math.floor(diff / 60_000)} 分钟前`;
  if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)} 小时前`;
  if (diff < 7 * 86_400_000) return `${Math.floor(diff / 86_400_000)} 天前`;
  return formatSyncClock(value);
}

// The last path segment is what tells branches apart; the full ref sits in the tooltip.
function splitBranch(branch: string) {
  const full = branch || 'main';
  return { full, short: full.slice(full.lastIndexOf('/') + 1) };
}

// Branch pickers filter by the full name, ignoring surrounding spaces and case.
function matchBranch(input: string, option?: DefaultOptionType) {
  return String(option?.value ?? '').toLowerCase().includes(input.trim().toLowerCase());
}

interface BranchOptionSource {
  // The branch the remote checks out by default.
  head?: string;
  // The saved default branch. It stays selectable even when the remote no longer has it.
  current?: string;
}

// One option per branch the remote has, in the order the server sorted them, the recently updated first.
function branchOptions(items: RepoBranch[], source: BranchOptionSource): DefaultOptionType[] {
  const byName = new Map<string, RepoBranch | undefined>(items.map((item): [string, RepoBranch] => [item.name, item]));
  const names = items.map((item) => item.name);
  if (source.current && !byName.has(source.current)) {
    byName.set(source.current, undefined);
    names.unshift(source.current);
  }
  return names.map((name) => {
    const updated = byName.get(name)?.updated_at;
    return {
      value: name,
      // Once picked, the select shows the title, so the chosen branch reads as its name alone.
      title: name,
      label: (
        <div style={branchOptionLine}>
          <span style={branchOptionName}>{name}</span>
          <Space size={4} style={branchOptionNote}>
            {source.current === name && (
              <Tag style={{ marginInlineEnd: 0 }}>当前</Tag>
            )}
            {source.head && source.head === name && (
              <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                远端默认
              </Tag>
            )}
            {updated && (
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {formatRelativeTime(updated)}
              </Typography.Text>
            )}
          </Space>
        </div>
      ),
    };
  });
}

// A name typed by hand that the picker has no option for. `remoteKnown` is true once the remote's branches were
// read, so a name missing from them can be pointed out.
function typedBranchOption(name: string, remoteKnown: boolean): DefaultOptionType {
  return {
    value: name,
    title: name,
    label: (
      <div style={branchOptionLine}>
        <span style={branchOptionName}>{name}</span>
        <Typography.Text type={remoteKnown ? 'warning' : 'secondary'} style={branchOptionNote}>
          {remoteKnown ? '远端没有这个分支' : '使用填写的分支名'}
        </Typography.Text>
      </div>
    ),
  };
}

interface BranchFieldProps {
  value?: string;
  onChange?: (value: string) => void;
  options: DefaultOptionType[];
  // Whether the remote's branches have been read.
  remoteKnown: boolean;
  loading: boolean;
  // Raised when the dropdown opens, which is when the remote's branches are fetched.
  onOpen: () => void;
}

// The default-branch field of the add and edit form: a picker over the remote's branches that still takes a
// name typed by hand, for a remote that cannot be read right now.
function BranchField({ value, onChange, options, remoteKnown, loading, onOpen }: BranchFieldProps) {
  const [search, setSearch] = useState('');
  const typed = search.trim();
  const unmatched = typed && !options.some((option) => option.value === typed);
  return (
    <Select
      showSearch
      value={value}
      onChange={onChange}
      onSearch={setSearch}
      onOpenChange={(open) => {
        if (open) {
          onOpen();
        } else {
          setSearch('');
        }
      }}
      options={unmatched ? [typedBranchOption(typed, remoteKnown), ...options] : options}
      optionLabelProp="title"
      filterOption={matchBranch}
      // The dropdown is at least as wide as the field and sizes to its options: a dropdown opened while
      // the dialog is still zooming in must not keep the half-size width it measured mid-animation.
      popupMatchSelectWidth={false}
      loading={loading}
      notFoundContent={null}
      placeholder="main"
    />
  );
}

interface BranchSourceNoteProps {
  branches: UseQueryResult<RepoBranchList, Error>;
  onReload: () => void;
  // Shown while the remote has not been asked.
  idle: ReactNode;
}

// How the last request for the remote's branches went, with a way to ask again.
function BranchSourceNote({ branches, onReload, idle }: BranchSourceNoteProps) {
  if (branches.isFetching) {
    return <Typography.Text type="secondary">正在获取远端分支…</Typography.Text>;
  }
  if (branches.isError) {
    return (
      <Typography.Text type="danger">
        获取远端分支失败：{branches.error?.message}
        <Button type="link" size="small" style={{ height: 'auto', padding: 0 }} onClick={onReload}>
          重试
        </Button>
      </Typography.Text>
    );
  }
  if (branches.data) {
    return (
      <Typography.Text type="secondary">
        {branches.data.items.length === 0
          ? '远端没有分支。'
          : `远端共 ${branches.data.items.length} 个分支，最近更新的排在前面。`}
        <Button type="link" size="small" style={{ height: 'auto', padding: 0 }} onClick={onReload}>
          刷新
        </Button>
      </Typography.Text>
    );
  }
  return <>{idle}</>;
}

interface RepoBranchModalProps {
  projectId: string;
  repo: ProjectRepo;
  // The version the repositories follow. While there is one, the default branch is its ref for the repository.
  currentVersion?: ProjectVersion;
  onClose: () => void;
}

// Switching the default branch is routine, so it has an entry of its own: the remote is asked with the saved
// address and credentials, and nothing else about the repository can be changed here.
function RepoBranchModal({ projectId, repo, currentVersion, onClose }: RepoBranchModalProps) {
  const qc = useQueryClient();
  // The parent unmounts the dialog once it has faded out, so that the next one starts clean.
  const [open, setOpen] = useState(true);
  const current = splitBranch(repo.prod_branch).full;
  const [branch, setBranch] = useState(current);
  const branches = useQuery({
    queryKey: ['project-repo-branches', projectId, repo.id],
    queryFn: () =>
      api.listProjectRepoBranches(projectId, {
        repo_id: repo.id,
        url: repo.url,
        auth_type: repo.auth_type,
        username: repo.username ?? '',
      }),
    staleTime: 60_000,
  });
  const switchMut = useMutation({
    mutationFn: () => api.updateProjectRepoBranch(projectId, repo.id, branch),
    onSuccess: (saved) => {
      message.success(`已将「${saved.name}」的默认分支切换为 ${saved.prod_branch}`);
      void qc.invalidateQueries({ queryKey: ['project-repos', projectId] });
      // The current version holds the branch too, so its listing shows the new one.
      void qc.invalidateQueries({ queryKey: ['project-versions', projectId] });
      setOpen(false);
    },
    onError: (e: Error) => message.error(e.message),
  });

  return (
    <Modal
      title="切换分支"
      open={open}
      width={560}
      okText="切换"
      cancelText="取消"
      okButtonProps={{ disabled: branch === current }}
      confirmLoading={switchMut.isPending}
      onOk={() => switchMut.mutate()}
      onCancel={() => setOpen(false)}
      afterClose={onClose}
    >
      <Typography.Paragraph type="secondary">
        「{repo.name}」当前的默认分支是 <Typography.Text code>{current}</Typography.Text>
        {currentVersion ? (
          <>
            ，来自当前版本 <Typography.Text strong>{currentVersion.version}</Typography.Text>
            。切换后，当前版本里这个仓库的版本一并更新，工单 Agent 下次排查时读取新分支的最新代码；新分支带来新的代码变更时，该版本会重新分析。
          </>
        ) : (
          '。切换后，工单 Agent 下次排查时读取新分支的最新代码。'
        )}
      </Typography.Paragraph>
      <Select
        showSearch
        autoFocus
        aria-label="默认分支"
        value={branch}
        onChange={(next: string) => setBranch(next)}
        options={branchOptions(branches.data?.items ?? [], { head: branches.data?.head, current })}
        optionLabelProp="title"
        filterOption={matchBranch}
        popupMatchSelectWidth={false}
        loading={branches.isFetching}
        notFoundContent={branches.isFetching ? '正在获取远端分支…' : '没有匹配的分支'}
        style={{ width: '100%' }}
      />
      {/* The line keeps its height while the note changes, so the dialog does not jump. */}
      <div style={{ marginTop: 8, minHeight: 22 }}>
        <BranchSourceNote branches={branches} onReload={() => void branches.refetch()} idle={null} />
      </div>
    </Modal>
  );
}

// What the add and edit form holds for the remote. The server fills in what is left blank from the saved
// repository, the secret included.
function formBranchQuery(values: Partial<ProjectRepoInput>, editing: ProjectRepo | null): RepoBranchQuery {
  const authType = values.auth_type ?? 'none';
  const query: RepoBranchQuery = {
    url: (values.url ?? '').trim(),
    auth_type: authType,
    username: (values.username ?? '').trim(),
  };
  if (editing) query.repo_id = editing.id;
  if (authType !== 'none' && !values.clear_secret) query.secret = (values.secret ?? '').trim();
  return query;
}

function RepoSyncCell({ repo }: { repo: ProjectRepo }) {
  const syncedAt = repo.last_synced_at;
  const error = (repo.last_sync_error ?? '').trim();
  if (error) {
    return (
      <Tooltip placement="topLeft" title={error}>
        <div>
          <Typography.Text type="danger">同步失败</Typography.Text>
          {syncedAt && (
            <Typography.Text type="secondary" style={{ display: 'block', fontSize: 12 }}>
              上次成功 {formatRelativeTime(syncedAt)}
            </Typography.Text>
          )}
        </div>
      </Tooltip>
    );
  }
  if (!syncedAt) {
    return <Typography.Text type="secondary">尚未同步</Typography.Text>;
  }
  return (
    <Tooltip placement="topLeft" title={`最近一次同步：${formatSyncClock(syncedAt, true, true)}`}>
      <div>
        <span>{formatRelativeTime(syncedAt)}</span>
        <Typography.Text type="secondary" style={{ display: 'block', fontSize: 12 }}>
          {formatSyncClock(syncedAt)}
        </Typography.Text>
      </div>
    </Tooltip>
  );
}

interface ProjectReposPanelProps {
  projectId: string;
  readonly?: boolean;
}

export function ProjectReposPanel({ projectId, readonly = false }: ProjectReposPanelProps) {
  const qc = useQueryClient();
  const [form] = Form.useForm<ProjectRepoInput>();
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<ProjectRepo | null>(null);
  const [branchRepo, setBranchRepo] = useState<ProjectRepo | null>(null);
  // Each time the form opens counts as a new session, so that the branches fetched for one repository are
  // never offered for another.
  const [formSession, setFormSession] = useState(0);
  const authType = Form.useWatch('auth_type', form) ?? 'none';
  const clearSecret = Form.useWatch('clear_secret', form) === true;
  const repoURL = Form.useWatch('url', form) ?? '';

  // Poll so the relative sync age stays fresh and a sync that just finished shows up on its own.
  const repos = useQuery({
    queryKey: ['project-repos', projectId],
    queryFn: () => api.listProjectRepos(projectId),
    enabled: projectId.length > 0,
    refetchInterval: 60_000,
  });

  // The version the repositories follow. While there is one, the default branch of a repository is its ref
  // in that version, and the two change together.
  const versions = useQuery({
    queryKey: ['project-versions', projectId],
    queryFn: () => api.listProjectVersions(projectId),
    enabled: projectId.length > 0,
  });
  const currentVersion = versions.data?.items.find((item) => item.is_current);

  // Read on demand only: the request carries whatever the form holds, a typed secret included.
  const formBranches = useQuery({
    queryKey: ['project-repo-branches', projectId, 'form', formSession],
    queryFn: () => api.listProjectRepoBranches(projectId, formBranchQuery(form.getFieldsValue(), editing)),
    enabled: false,
  });
  const canListBranches = repoURL.trim() !== '';

  const saveMut = useMutation({
    mutationFn: (vars: { repoId?: string; body: ProjectRepoInput }) =>
      vars.repoId
        ? api.updateProjectRepo(projectId, vars.repoId, vars.body)
        : api.createProjectRepo(projectId, vars.body),
    onSuccess: (saved, vars) => {
      message.success(vars.repoId ? `已更新 ${saved.name}` : `已添加 ${saved.name}`);
      setOpen(false);
      setEditing(null);
      form.resetFields();
      void qc.invalidateQueries({ queryKey: ['project-repos', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const deleteMut = useMutation({
    mutationFn: (repoId: string) => api.deleteProjectRepo(projectId, repoId),
    onSuccess: () => {
      message.success('仓库已删除');
      void qc.invalidateQueries({ queryKey: ['project-repos', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  function openCreate() {
    setEditing(null);
    setFormSession((session) => session + 1);
    form.resetFields();
    setOpen(true);
  }

  function openEdit(repo: ProjectRepo) {
    setEditing(repo);
    setFormSession((session) => session + 1);
    form.setFieldsValue({
      name: repo.name,
      description: repo.description,
      url: repo.url,
      prod_branch: repo.prod_branch || 'main',
      auth_type: repo.auth_type,
      username: repo.username ?? '',
      secret: '',
      clear_secret: false,
    });
    setOpen(true);
  }

  function closeModal() {
    setOpen(false);
    setEditing(null);
    form.resetFields();
  }

  function submit(values: ProjectRepoInput) {
    const body: ProjectRepoInput = {
      name: values.name.trim(),
      description: (values.description ?? '').trim(),
      url: values.url.trim(),
      prod_branch: (values.prod_branch ?? '').trim() || 'main',
      auth_type: values.auth_type,
    };
    if (values.auth_type !== 'none') {
      body.username = (values.username ?? '').trim();
      if (editing && values.clear_secret) {
        body.clear_secret = true;
      } else {
        const secret = (values.secret ?? '').trim();
        if (secret) body.secret = secret;
      }
    }
    saveMut.mutate({ repoId: editing?.id, body });
  }

  // Fixed layout with a numeric scroll floor keeps every column readable on a laptop screen:
  // the Git address flexes and truncates instead of pushing the actions off-screen.
  const columns: ColumnsType<ProjectRepo> = [
    {
      title: '仓库',
      dataIndex: 'name',
      width: 130,
      render: (_, record) => (
        <div style={{ minWidth: 0 }} title={record.description || undefined}>
          <div style={clipLine}>
            <Typography.Text strong>{record.name}</Typography.Text>
          </div>
          {record.description && (
            <div style={clipLine}>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {record.description}
              </Typography.Text>
            </div>
          )}
        </div>
      ),
    },
    {
      title: 'Git 地址',
      dataIndex: 'url',
      ellipsis: { showTitle: false },
      render: (url: string) => (
        <Tooltip placement="topLeft" title={url}>
          {url}
        </Tooltip>
      ),
    },
    {
      title: '默认分支',
      dataIndex: 'prod_branch',
      width: 232,
      ellipsis: { showTitle: false },
      render: (branch: string, record) => {
        const { full, short } = splitBranch(branch);
        if (readonly) {
          return (
            <Tooltip placement="topLeft" title={full}>
              <Typography.Text style={branchFont}>{short}</Typography.Text>
            </Tooltip>
          );
        }
        return (
          <Tooltip placement="topLeft" title={`切换默认分支，当前是 ${full}`}>
            <Button
              type="text"
              size="small"
              aria-label={`切换「${record.name}」的默认分支`}
              onClick={() => setBranchRepo(record)}
              style={{ maxWidth: '100%', padding: '0 2px' }}
            >
              <span style={{ ...branchOptionLine, gap: 4, fontSize: 12, maxWidth: '100%', minWidth: 0 }}>
                <span style={{ ...clipLine, ...branchFont }}>{short}</span>
                <EditOutlined style={{ flex: 'none', fontSize: 12, color: '#94a3b8' }} />
              </span>
            </Button>
          </Tooltip>
        );
      },
    },
    { title: '最近同步', dataIndex: 'last_synced_at', width: 120, render: (_, record) => <RepoSyncCell repo={record} /> },
    {
      title: '认证方式',
      dataIndex: 'auth_type',
      width: 160,
      render: (value: RepoAuthType, record) => (
        <Space size={4} wrap>
          <span>{AUTH_LABEL[value] ?? value}</span>
          {record.has_secret ? (
            <Tag color="green" style={{ marginInlineEnd: 0 }}>
              已配置凭证
            </Tag>
          ) : null}
        </Space>
      ),
    },
  ];

  if (!readonly) {
    columns.push({
      title: '操作',
      key: 'actions',
      width: 110,
      fixed: 'right',
      render: (_, record) => (
        <Space size={0}>
          <Button type="link" size="small" onClick={() => openEdit(record)}>
            编辑
          </Button>
          <Popconfirm
            title={`确定删除仓库「${record.name}」？`}
            okText="删除"
            cancelText="取消"
            okButtonProps={{ danger: true }}
            onConfirm={() => deleteMut.mutate(record.id)}
          >
            <Button type="link" size="small" danger>
              删除
            </Button>
          </Popconfirm>
        </Space>
      ),
    });
  }

  const needsAuth = authType !== 'none';

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 16, marginBottom: 12 }}>
        <div style={{ minWidth: 0 }}>
          <Typography.Text type="secondary">登记项目关联的 Git 仓库、默认分支和访问方式。</Typography.Text>
          {currentVersion && (
            <Typography.Text type="secondary" style={{ display: 'block', fontSize: 12 }}>
              当前版本 <Typography.Text strong>{currentVersion.version}</Typography.Text>
              ：各仓库的默认分支跟随当前版本，在这里切换分支会同步更新
              <Link to={projectSectionPath(projectId, 'versions')}>版本迭代</Link>
              里对应的引用。
            </Typography.Text>
          )}
        </div>
        {!readonly && (
          <Button type="primary" style={{ flex: 'none' }} onClick={openCreate}>
            添加仓库
          </Button>
        )}
      </div>

      {repos.error ? (
        <Alert type="error" showIcon style={{ marginBottom: 12 }} message={repos.error.message || '无法读取代码仓库'} />
      ) : null}

      <Card size="small" className="niuma-table-card" styles={{ body: { padding: 0 } }}>
        <Table<ProjectRepo>
          rowKey="id"
          size="small"
          tableLayout="fixed"
          scroll={{ x: 900 }}
          loading={repos.isLoading}
          dataSource={repos.data?.items ?? []}
          columns={columns}
          locale={{ emptyText: '尚未添加代码仓库' }}
          pagination={false}
        />
      </Card>

      {branchRepo && (
        <RepoBranchModal projectId={projectId} repo={branchRepo} currentVersion={currentVersion} onClose={() => setBranchRepo(null)} />
      )}

      <Modal
        title={editing ? '编辑仓库' : '添加仓库'}
        open={open}
        width={560}
        okText={editing ? '保存' : '添加'}
        cancelText="取消"
        confirmLoading={saveMut.isPending}
        onOk={() => form.submit()}
        onCancel={closeModal}
        forceRender
      >
        <Form
          form={form}
          layout="vertical"
          initialValues={{ prod_branch: 'main', auth_type: 'none', clear_secret: false }}
          onFinish={submit}
        >
          <Form.Item name="name" label="仓库名称" rules={[{ required: true, whitespace: true, message: '请填写仓库名称' }]}>
            <Input placeholder="erp-backend" autoComplete="off" />
          </Form.Item>
          <Form.Item name="description" label="备注说明">
            <Input placeholder="订单与库存核心服务" />
          </Form.Item>
          <Form.Item name="url" label="Git 地址" rules={[{ required: true, whitespace: true, message: '请填写 Git 地址' }]}>
            <Input placeholder="https://git.example.com/team/repo.git" autoComplete="off" />
          </Form.Item>
          <Form.Item
            name="prod_branch"
            label="默认分支"
            extra={
              canListBranches ? (
                <BranchSourceNote
                  branches={formBranches}
                  onReload={() => void formBranches.refetch()}
                  idle="展开后从远端获取分支，也可以直接填写分支名"
                />
              ) : (
                <Typography.Text type="secondary">填写 Git 地址后，可以从远端分支中选择</Typography.Text>
              )
            }
          >
            <BranchField
              options={branchOptions(formBranches.data?.items ?? [], {
                head: formBranches.data?.head,
                current: editing?.prod_branch,
              })}
              remoteKnown={formBranches.isSuccess}
              loading={formBranches.isFetching}
              onOpen={() => {
                if (canListBranches) void formBranches.refetch();
              }}
            />
          </Form.Item>
          <Form.Item name="auth_type" label="认证方式" rules={[{ required: true, message: '请选择认证方式' }]}>
            <Radio.Group
              options={[
                { value: 'none', label: '无需认证' },
                { value: 'http_basic', label: '账号密码' },
                { value: 'token', label: '访问令牌' },
              ]}
            />
          </Form.Item>
          {needsAuth ? (
            <>
              <Form.Item
                name="username"
                label="用户名"
                preserve={false}
                dependencies={['auth_type']}
                extra={authType === 'http_basic' ? '账号密码认证需要填写用户名' : '选填'}
                rules={[
                  ({ getFieldValue }) => ({
                    validator(_, value: unknown) {
                      const text = typeof value === 'string' ? value.trim() : '';
                      if (getFieldValue('auth_type') === 'http_basic' && !text) {
                        return Promise.reject(new Error('请填写用户名'));
                      }
                      return Promise.resolve();
                    },
                  }),
                ]}
              >
                <Input autoComplete="off" placeholder={authType === 'http_basic' ? 'git 用户名' : '可选'} />
              </Form.Item>
              <Form.Item
                name="secret"
                label={authType === 'token' ? '访问令牌' : '密码'}
                preserve={false}
                extra={editing ? (clearSecret ? '将删除已保存的凭证' : '留空则保持原凭证不变') : undefined}
              >
                <Input.Password autoComplete="new-password" disabled={editing ? clearSecret : false} />
              </Form.Item>
              {editing ? (
                <Form.Item name="clear_secret" valuePropName="checked" preserve={false}>
                  <Checkbox>清除已保存凭证</Checkbox>
                </Form.Item>
              ) : null}
            </>
          ) : null}
        </Form>
      </Modal>
    </div>
  );
}
