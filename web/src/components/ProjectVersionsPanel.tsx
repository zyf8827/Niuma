import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import {
  Alert,
  Button,
  Card,
  Checkbox,
  Drawer,
  Form,
  Input,
  Modal,
  Popconfirm,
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
import { useState, type CSSProperties } from 'react';
import { api } from '../api/client';
import { projectSectionPath } from '../layouts/projectSections';
import type {
  ProjectRepo,
  ProjectVersion,
  ProjectVersionInput,
  ProjectVersionRepo,
  ProjectVersionReviewItem,
  ProjectVersionReviewStatus,
  ProjectVersionVerdict,
  RepoBranch,
  RepoBranchList,
} from '../types/domain';

const REVIEW_STATUS: Record<ProjectVersionReviewStatus, { label: string; color: string }> = {
  pending: { label: '待分析', color: 'default' },
  running: { label: '分析中', color: 'processing' },
  completed: { label: '已完成', color: 'success' },
  failed: { label: '失败', color: 'error' },
  // Nothing to review: a first version, or one whose repositories did not move.
  skipped: { label: '无需分析', color: 'default' },
};

const VERDICT: Record<ProjectVersionVerdict, { label: string; color: string }> = {
  updated: { label: '已更新', color: 'green' },
  unchanged: { label: '无需更新', color: 'default' },
  needs_human: { label: '需人工处理', color: 'warning' },
};

const MEMORY_ROLE: Record<string, string> = {
  dispatcher: '调度 Agent 记忆',
  ticket: '工单 Agent 记忆',
  curator: '总结 Agent 记忆',
};

const clipLine: CSSProperties = { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' };
const refFont: CSSProperties = { fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace', fontSize: 12 };
// A ref and its age sit on one line, the way the forges list them.
const refOptionLine: CSSProperties = { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 16 };
const refOptionName: CSSProperties = { ...clipLine, ...refFont, maxWidth: 360 };

function formatTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
}

function shortSha(sha: string): string {
  return sha.length > 8 ? sha.slice(0, 8) : sha;
}

// A ref is a branch or tag name, or a commit hash; a hash reads better short.
function shortRef(ref: string): string {
  return /^[0-9a-f]{40}$/i.test(ref) ? shortSha(ref) : ref;
}

// A version records the commit its ref resolved to; a ref the repository did not have left none.
function commitLabel(commit: string): string {
  return commit ? shortSha(commit) : '未解析到提交';
}

function inFlight(status: ProjectVersionReviewStatus): boolean {
  return status === 'pending' || status === 'running';
}

// How many entries ended in each verdict.
function tally(items: ProjectVersionReviewItem[]) {
  const counts = { updated: 0, unchanged: 0, needs_human: 0 };
  for (const item of items) counts[item.verdict]++;
  return counts;
}

// What the review changed, in one line; empty when it examined nothing.
function outcomeText(version: ProjectVersion): string {
  const counts = tally(version.review_items);
  const parts: string[] = [];
  if (counts.updated) parts.push(`更新 ${counts.updated} 处`);
  if (counts.needs_human) parts.push(`${counts.needs_human} 处需人工处理`);
  if (counts.unchanged) parts.push(`${counts.unchanged} 处核对后无需更新`);
  return parts.join('，');
}

function RepoRefCell({ refs }: { refs: ProjectVersionRepo[] }) {
  if (refs.length === 0) {
    return <Typography.Text type="secondary">未关联仓库</Typography.Text>;
  }
  return (
    <div style={{ minWidth: 0 }}>
      {refs.map((ref) => {
        const moved = !!ref.from_commit && ref.from_commit !== ref.commit;
        const title = [
          `本版本提交 ${commitLabel(ref.commit)}`,
          ref.from_commit ? `上一版本提交 ${commitLabel(ref.from_commit)}` : '上一版本没有这个仓库的记录',
          moved ? `区间内 ${ref.commit_count} 个提交` : '与上一版本相同',
        ].join('\n');
        return (
          <Tooltip key={ref.repo_id} placement="topLeft" title={<span style={{ whiteSpace: 'pre-line' }}>{title}</span>}>
            <div style={{ ...clipLine, ...refFont }}>
              <Typography.Text>{ref.repo_name}</Typography.Text>{' '}
              <Typography.Text type={moved ? undefined : 'secondary'}>{shortRef(ref.ref)}</Typography.Text>
              {moved && (
                <Typography.Text type="secondary" style={{ marginLeft: 6 }}>{ref.commit_count} 个提交</Typography.Text>
              )}
            </div>
          </Tooltip>
        );
      })}
    </div>
  );
}

function ReviewStatusCell({ status }: { status: ProjectVersionReviewStatus }) {
  const meta = REVIEW_STATUS[status];
  return <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>{meta.label}</Tag>;
}

function OutcomeCell({ version }: { version: ProjectVersion }) {
  if (version.review_status === 'skipped') {
    // Without a baseline the version was only recorded; with one, nothing moved.
    const baselined = version.repo_refs.some((ref) => ref.from_commit);
    return (
      <Tooltip placement="topLeft" title={version.summary}>
        <Typography.Text type="secondary">{baselined ? '无代码变更' : '仅记录基线'}</Typography.Text>
      </Tooltip>
    );
  }
  if (inFlight(version.review_status)) {
    return <Typography.Text type="secondary">分析完成后显示</Typography.Text>;
  }
  if (version.review_status === 'failed') {
    return (
      <Tooltip placement="topLeft" title={version.review_error}>
        <Typography.Text type="danger">分析失败</Typography.Text>
      </Tooltip>
    );
  }
  const text = outcomeText(version);
  return text ? <span>{text}</span> : <Typography.Text type="secondary">没有核对任何条目</Typography.Text>;
}

const sectionTitle: CSSProperties = { fontSize: 13, fontWeight: 600, margin: '20px 0 8px' };

function VersionDetailDrawer({ projectId, version, onClose }: { projectId: string; version: ProjectVersion; onClose: () => void }) {
  const itemColumns: ColumnsType<ProjectVersionReviewItem> = [
    {
      title: '对象',
      dataIndex: 'target',
      width: 280,
      render: (target: string, item) =>
        item.kind === 'memory' ? (
          <Link to={`/projects/${projectId}/settings/memory`}>{MEMORY_ROLE[target] ?? target}</Link>
        ) : (
          <Link to={`/projects/${projectId}/knowledge?doc=${encodeURIComponent(target)}`} style={{ ...refFont, wordBreak: 'break-all' }}>
            {target}
          </Link>
        ),
    },
    {
      title: '结论',
      dataIndex: 'verdict',
      width: 110,
      render: (verdict: ProjectVersionVerdict) => {
        const meta = VERDICT[verdict] ?? { label: verdict, color: 'default' };
        return <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>{meta.label}</Tag>;
      },
    },
    { title: '理由', dataIndex: 'reason', render: (reason: string) => <span style={{ wordBreak: 'break-word' }}>{reason}</span> },
    {
      title: '证据',
      dataIndex: 'evidence',
      width: 200,
      render: (evidence?: string[]) =>
        evidence?.length ? (
          <div>
            {evidence.map((item, index) => (
              <div key={index} style={{ ...clipLine, ...refFont }} title={item}>
                {item}
              </div>
            ))}
          </div>
        ) : (
          <Typography.Text type="secondary">—</Typography.Text>
        ),
    },
  ];

  return (
    <Drawer
      title={
        <>
          版本 <Typography.Text code>{version.version}</Typography.Text> 的分析详情
        </>
      }
      open
      width={780}
      onClose={onClose}
    >
      {version.review_error && <Alert type="error" showIcon style={{ marginBottom: 12 }} message="分析失败" description={version.review_error} />}

      <div style={sectionTitle}>各仓库版本</div>
      <div style={{ minWidth: 0 }}>
        {version.repo_refs.map((ref) => (
          <div key={ref.repo_id} style={{ ...clipLine, ...refFont, lineHeight: '24px' }}>
            <Typography.Text>{ref.repo_name}</Typography.Text> {shortRef(ref.ref)}
            <Typography.Text type="secondary" style={{ marginLeft: 12 }}>
              {ref.from_commit
                ? ref.from_commit === ref.commit
                  ? `与上一版本相同（${commitLabel(ref.commit)}）`
                  : `${commitLabel(ref.from_commit)} → ${commitLabel(ref.commit)}，${ref.commit_count} 个提交`
                : `提交 ${commitLabel(ref.commit)}，上一版本没有记录`}
            </Typography.Text>
          </div>
        ))}
      </div>

      <div style={sectionTitle}>分析总结</div>
      <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', marginBottom: 0 }}>
        {version.summary || '（没有总结）'}
      </Typography.Paragraph>

      <div style={sectionTitle}>逐条结论</div>
      <Table<ProjectVersionReviewItem>
        rowKey={(item) => `${item.kind}:${item.target}`}
        size="small"
        tableLayout="fixed"
        scroll={{ x: 720 }}
        pagination={false}
        dataSource={version.review_items}
        columns={itemColumns}
        locale={{ emptyText: '没有核对任何知识条目或角色记忆' }}
      />
      <Typography.Paragraph type="secondary" style={{ marginTop: 12, marginBottom: 0, fontSize: 12 }}>
        「已更新」的内容已写入知识库与角色记忆，各有一次 Git 提交，可在各自的变更历史里回滚。
      </Typography.Paragraph>
    </Drawer>
  );
}

// Ref pickers filter by the full name, ignoring surrounding spaces and case.
function matchRef(input: string, option?: DefaultOptionType): boolean {
  return String(option?.value ?? '').toLowerCase().includes(input.trim().toLowerCase());
}

// The tags and then the branches of one listing, each group only when it has something.
function refOptions(list?: RepoBranchList): DefaultOptionType[] {
  const option = (item: RepoBranch): DefaultOptionType => ({
    value: item.name,
    // Once picked, the select shows the title, so the chosen ref reads as its name alone.
    title: item.name,
    label: (
      <div style={refOptionLine}>
        <span style={refOptionName}>{item.name}</span>
        {item.updated_at && (
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {formatTime(item.updated_at)}
          </Typography.Text>
        )}
      </div>
    ),
  });
  const groups: DefaultOptionType[] = [];
  if (list?.tags.length) groups.push({ label: '标签', options: list.tags.map(option) });
  if (list?.items.length) groups.push({ label: '分支', options: list.items.map(option) });
  return groups;
}

function hasRefOption(options: DefaultOptionType[], value: string): boolean {
  return options.some((group) => (group.options ?? []).some((option: DefaultOptionType) => option.value === value));
}

// A ref typed by hand that the picker has no option for, a commit hash for instance.
function typedRefOption(name: string): DefaultOptionType {
  return {
    value: name,
    title: name,
    label: (
      <div style={refOptionLine}>
        <span style={refOptionName}>{name}</span>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          使用填写的引用
        </Typography.Text>
      </div>
    ),
  };
}

interface VersionRefFieldProps {
  projectId: string;
  repo: ProjectRepo;
  value?: string;
  onChange?: (value: string) => void;
}

// The version field of one repository: a picker over the remote's tags and branches that still takes a
// name or commit hash typed by hand.
function VersionRefField({ projectId, repo, value, onChange }: VersionRefFieldProps) {
  const [search, setSearch] = useState('');
  // Read when the dropdown opens: asking the remote takes a moment, and most picks continue the
  // previous version.
  const refs = useQuery({
    queryKey: ['project-repo-branches', projectId, repo.id, 'version'],
    queryFn: () =>
      api.listProjectRepoBranches(projectId, {
        repo_id: repo.id,
        url: repo.url,
        auth_type: repo.auth_type,
        username: repo.username ?? '',
      }),
    enabled: false,
    staleTime: 60_000,
  });
  const typed = search.trim();
  const options = refOptions(refs.data);
  const unmatched = typed && !hasRefOption(options, typed);
  return (
    <>
      <Select
        showSearch
        aria-label={`「${repo.name}」的版本引用`}
        value={value}
        onChange={onChange}
        onSearch={setSearch}
        onOpenChange={(open) => {
          if (open) {
            void refs.refetch();
          } else {
            setSearch('');
          }
        }}
        options={unmatched ? [typedRefOption(typed), ...options] : options}
        optionLabelProp="title"
        filterOption={matchRef}
        popupMatchSelectWidth={false}
        loading={refs.isFetching}
        notFoundContent={refs.isFetching ? '正在获取远端分支与标签…' : '没有匹配的引用'}
        placeholder="分支、标签或提交号"
        style={{ width: '100%' }}
      />
      {/* The line keeps its height while the note changes, so the dialog does not jump. */}
      <div style={{ marginTop: 4, minHeight: 22 }}>
        {refs.isFetching ? (
          <Typography.Text type="secondary">正在获取远端分支与标签…</Typography.Text>
        ) : refs.isError ? (
          <Typography.Text type="danger">
            获取远端分支与标签失败：{refs.error?.message}
            <Button type="link" size="small" style={{ height: 'auto', padding: 0 }} onClick={() => void refs.refetch()}>
              重试
            </Button>
          </Typography.Text>
        ) : refs.data ? (
          <Typography.Text type="secondary">
            远端共 {refs.data.tags.length} 个标签、{refs.data.items.length} 个分支，也可以直接填写提交号。
          </Typography.Text>
        ) : (
          <Typography.Text type="secondary">也可以直接填写分支名、标签名或提交号。</Typography.Text>
        )}
      </div>
    </>
  );
}

interface CreateVersionModalProps {
  projectId: string;
  repos: ProjectRepo[];
  // The newest version. What it held for each repository is where the next one starts, and it is what the
  // new one is compared with.
  previous?: ProjectVersion;
  onClose: () => void;
}

interface VersionFormValues {
  version: string;
  refs: Record<string, string>;
  // Only offered once the project has a version: the first one is current whatever the form says.
  current: boolean;
}

function CreateVersionModal({ projectId, repos, previous, onClose }: CreateVersionModalProps) {
  const qc = useQueryClient();
  // The parent unmounts the dialog once it has faded out, so that the next one starts clean.
  const [open, setOpen] = useState(true);
  const [form] = Form.useForm<VersionFormValues>();
  const createMut = useMutation({
    mutationFn: (body: ProjectVersionInput) => api.createProjectVersion(projectId, body),
    onSuccess: (saved) => {
      const savedText = `已记录版本 ${saved.version}`;
      message.success(
        inFlight(saved.review_status)
          ? `${savedText}，正在分析本版本的变更`
          : saved.is_current && previous
            ? `${savedText}，各代码仓库的默认分支已一起切换`
            : savedText,
      );
      setOpen(false);
      void qc.invalidateQueries({ queryKey: ['project-versions', projectId] });
      if (saved.is_current) void qc.invalidateQueries({ queryKey: ['project-repos', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  // What the previous version held for each repository is where the next one starts. A first version
  // is the baseline, so each repository starts from the default branch it is on: recorded as it is, the
  // version moves nothing when it becomes current.
  const initialRefs: Record<string, string> = {};
  for (const repo of repos) {
    const held = previous?.repo_refs.find((ref) => ref.repo_id === repo.id);
    initialRefs[repo.id] = held?.ref ?? (previous ? '' : repo.prod_branch || 'main');
  }

  function submit(values: VersionFormValues) {
    createMut.mutate({
      version: values.version.trim(),
      // Every repository has its place: the form does not submit without one for each.
      repos: repos.map((repo) => ({ repo_id: repo.id, ref: (values.refs[repo.id] ?? '').trim() })),
      current: !!previous && values.current === true,
    });
  }

  return (
    <Modal
      title={previous ? `新建版本（上一版本 ${previous.version}）` : '新建版本'}
      open={open}
      width={640}
      okText={previous ? '保存并分析' : '保存'}
      cancelText="取消"
      confirmLoading={createMut.isPending}
      onOk={() => form.submit()}
      onCancel={() => setOpen(false)}
      afterClose={onClose}
    >
      <Form<VersionFormValues>
        form={form}
        layout="vertical"
        onFinish={submit}
        initialValues={{ version: '', refs: initialRefs, current: false }}
      >
        <Form.Item
          name="version"
          label="产品版本号"
          rules={[
            { required: true, whitespace: true, message: '请填写版本号' },
            { pattern: /^[vV]?\d+[a-z0-9_+-]*(\.\d+[a-z0-9_+-]*)*$/i, message: '请使用 2.5.1 或 v2.5.1 这样的点分数字' },
          ]}
        >
          <Input placeholder={previous ? `要大于 ${previous.version}，例如再往上一位` : '例如 v2.5.1'} autoFocus />
        </Form.Item>
        <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
          每个代码仓库都要指定本版本对应的分支、标签或提交号。
          {previous
            ? '保存后分析上一版本到本版本的变更，并复核知识库与角色记忆。'
            : '首个版本创建后即为当前版本，各代码仓库的默认分支切换为下面指定的引用；它只记录基线，不做分析。'}
        </Typography.Paragraph>
        {repos.map((repo) => {
          const held = previous?.repo_refs.find((ref) => ref.repo_id === repo.id);
          return (
            <Form.Item
              key={repo.id}
              name={['refs', repo.id]}
              label={repo.name}
              extra={
                held
                  ? `上一版本 ${previous?.version}：${shortRef(held.ref)}（${commitLabel(held.commit)}）`
                  : previous
                    ? '上一版本没有这个仓库的记录，本版本没有可对比的基线'
                    : undefined
              }
              rules={[{ required: true, whitespace: true, message: '请选择版本引用' }]}
            >
              <VersionRefField projectId={projectId} repo={repo} />
            </Form.Item>
          );
        })}
        {repos.length === 0 && <Alert type="info" showIcon message="项目还没有代码仓库，本版本只记录版本号。" />}
        {previous && (
          <Form.Item name="current" valuePropName="checked" style={{ marginBottom: 0 }}>
            <Checkbox>创建后设为当前版本，各代码仓库的默认分支一起切换到本版本</Checkbox>
          </Form.Item>
        )}
      </Form>
    </Modal>
  );
}

interface ProjectVersionsPanelProps {
  projectId: string;
  readonly?: boolean;
}

export function ProjectVersionsPanel({ projectId, readonly = false }: ProjectVersionsPanelProps) {
  const qc = useQueryClient();
  // The repositories of the project, which every version has to name in full. The query key is the one
  // the repository page uses.
  const repos = useQuery({
    queryKey: ['project-repos', projectId],
    queryFn: () => api.listProjectRepos(projectId),
    enabled: projectId.length > 0,
  });
  // A review in progress is followed until it ends; otherwise the list only keeps its ages fresh.
  const versions = useQuery({
    queryKey: ['project-versions', projectId],
    queryFn: () => api.listProjectVersions(projectId),
    enabled: projectId.length > 0,
    refetchInterval: (query) => (query.state.data?.items.some((item) => inFlight(item.review_status)) ? 3000 : 60_000),
  });
  const [creating, setCreating] = useState(false);
  const [detail, setDetail] = useState<ProjectVersion | null>(null);

  const reviewMut = useMutation({
    mutationFn: (version: ProjectVersion) => api.reviewProjectVersion(projectId, version.id),
    onSuccess: () => {
      message.success('已开始重新分析');
      void qc.invalidateQueries({ queryKey: ['project-versions', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });
  const currentMut = useMutation({
    mutationFn: (version: ProjectVersion) => api.setCurrentProjectVersion(projectId, version.id),
    onSuccess: (saved) => {
      message.success(`已切换到版本 ${saved.version}，各代码仓库的默认分支已一起切换`);
      void qc.invalidateQueries({ queryKey: ['project-versions', projectId] });
      void qc.invalidateQueries({ queryKey: ['project-repos', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });
  const deleteMut = useMutation({
    mutationFn: (version: ProjectVersion) => api.deleteProjectVersion(projectId, version.id),
    onSuccess: () => {
      message.success('已删除该版本记录');
      setDetail(null);
      void qc.invalidateQueries({ queryKey: ['project-versions', projectId] });
      void qc.invalidateQueries({ queryKey: ['project-repos', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const items = versions.data?.items ?? [];
  // The current version is the one the repositories follow. The newest record is another thing: it is
  // what a new version is compared with, and the only one that can be deleted.
  const current = items.find((item) => item.is_current);
  const newest = items[0];

  const columns: ColumnsType<ProjectVersion> = [
    {
      title: '版本',
      dataIndex: 'version',
      width: 170,
      render: (version: string, record) => (
        <div style={{ minWidth: 0 }}>
          <div style={{ ...clipLine, display: 'flex', alignItems: 'center', gap: 6 }}>
            <Typography.Text strong style={{ ...clipLine }}>{version}</Typography.Text>
            {record.is_current && <Tag color="blue" style={{ flex: 'none', marginInlineEnd: 0 }}>当前</Tag>}
          </div>
          <Typography.Text type="secondary" style={{ ...clipLine, display: 'block', fontSize: 12 }}>
            {record.created_by || '未知'} · {formatTime(record.created_at)}
          </Typography.Text>
        </div>
      ),
    },
    { title: '各仓库版本', dataIndex: 'repo_refs', render: (refs: ProjectVersionRepo[]) => <RepoRefCell refs={refs} /> },
    { title: '分析状态', dataIndex: 'review_status', width: 100, render: (status: ProjectVersionReviewStatus) => <ReviewStatusCell status={status} /> },
    { title: '更新结果', key: 'outcome', width: 230, render: (_, record) => <OutcomeCell version={record} /> },
    {
      title: '操作',
      key: 'actions',
      width: readonly ? 80 : 300,
      fixed: 'right',
      render: (_, record) => (
        <Space size={0}>
          <Button type="link" size="small" onClick={() => setDetail(record)}>
            详情
          </Button>
          {!readonly && (
            <>
              {/* The repositories of the project follow the current version, so switching it moves them all. */}
              {!record.is_current && (
                <Popconfirm
                  title={`将当前版本切换为「${record.version}」？`}
                  description="各代码仓库的默认分支一起切换到这个版本的引用，工单 Agent 下次排查时读取新分支的最新代码。"
                  okText="切换"
                  cancelText="取消"
                  onConfirm={() => currentMut.mutate(record)}
                >
                  <Button type="link" size="small" loading={currentMut.isPending && currentMut.variables?.id === record.id}>
                    设为当前版本
                  </Button>
                </Popconfirm>
              )}
              {(record.review_status === 'completed' || record.review_status === 'failed') && (
                <Button
                  type="link"
                  size="small"
                  loading={reviewMut.isPending && reviewMut.variables?.id === record.id}
                  onClick={() => reviewMut.mutate(record)}
                >
                  重新分析
                </Button>
              )}
              {/* Only the newest record goes, so a mistyped version number can be corrected. */}
              {newest?.id === record.id && !inFlight(record.review_status) && (
                <Popconfirm
                  title={`确定删除版本「${record.version}」的记录？`}
                  description={
                    !record.is_current
                      ? '只删除这条版本记录，分析已写入的知识库与角色记忆不会回滚。'
                      : items.length > 1
                        ? `它是当前版本，删除后当前版本变为 ${items.find((item) => item.id !== record.id)?.version}，各代码仓库的默认分支随之切换。分析已写入的知识库与角色记忆不会回滚。`
                        : '它是唯一的一条版本记录，删除后不再有当前版本，各代码仓库沿用现在的默认分支。分析已写入的知识库与角色记忆不会回滚。'
                  }
                  okText="删除"
                  cancelText="取消"
                  okButtonProps={{ danger: true }}
                  onConfirm={() => deleteMut.mutate(record)}
                >
                  <Button type="link" size="small" danger>
                    删除
                  </Button>
                </Popconfirm>
              )}
            </>
          )}
        </Space>
      ),
    },
  ];

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 16, marginBottom: 12 }}>
        <Typography.Text type="secondary">
          记录产品版本对应的各代码仓库版本。当前版本决定各仓库的默认分支；版本号递增时自动分析两个版本之间的代码变更，并复核知识库与角色记忆。
        </Typography.Text>
        {/* The form starts from where the repositories are, so it opens once their list is in. */}
        {!readonly && (
          <Button type="primary" style={{ flex: 'none' }} disabled={!repos.isSuccess} onClick={() => setCreating(true)}>
            新建版本
          </Button>
        )}
      </div>
      <div style={{ marginBottom: 12, display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
        {current ? (
          <Typography.Text type="secondary">
            当前版本 <Typography.Text strong>{current.version}</Typography.Text>
            ，各代码仓库的默认分支与它保持一致：切换当前版本会一起切换，在
            <Link to={projectSectionPath(projectId, 'repos')}>代码仓库</Link>
            里切换分支也会同步更新它。
          </Typography.Text>
        ) : versions.isSuccess ? (
          <Typography.Text type="secondary">还没有记录版本。记录后，各代码仓库的默认分支跟随当前版本。</Typography.Text>
        ) : null}
      </div>

      {versions.error ? (
        <Alert type="error" showIcon style={{ marginBottom: 12 }} message={versions.error.message || '无法读取版本列表'} />
      ) : null}

      <Card size="small" className="niuma-table-card" styles={{ body: { padding: 0 } }}>
        <Table<ProjectVersion>
          rowKey="id"
          size="small"
          tableLayout="fixed"
          scroll={{ x: 1180 }}
          loading={versions.isLoading}
          dataSource={items}
          columns={columns}
          locale={{ emptyText: '还没有记录版本' }}
          pagination={{ pageSize: 10, hideOnSinglePage: true, showSizeChanger: false }}
        />
      </Card>

      {detail && <VersionDetailDrawer projectId={projectId} version={detail} onClose={() => setDetail(null)} />}

      {creating && (
        <CreateVersionModal
          projectId={projectId}
          repos={repos.data?.items ?? []}
          previous={newest}
          onClose={() => setCreating(false)}
        />
      )}
    </div>
  );
}
