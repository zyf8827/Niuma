import { DiffOutlined, RollbackOutlined } from '@ant-design/icons';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Drawer,
  List,
  Popconfirm,
  Space,
  Spin,
  Tag,
  Typography,
  theme,
} from 'antd';
import { useState, type CSSProperties, type ReactNode } from 'react';
import { api } from '../api/client';
import type { AgentMemoryChange, AgentRole } from '../types/domain';

// Entries per page of the change history. The list opens with one page and
// 「查看更多」 appends another on every click.
const PAGE_SIZE = 10;

function formatTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  });
}

function errorText(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback;
}

type DiffLine = { kind: 'hunk' | 'add' | 'remove' | 'context'; text: string };

// Keeps the lines of a unified diff and drops its file headers, whose `---`
// and `+++` prefixes would otherwise read as a removed and an added line.
function parseDiff(diff: string): DiffLine[] {
  const lines: DiffLine[] = [];
  let inHunk = false;
  for (const raw of diff.split('\n')) {
    if (raw.startsWith('@@')) {
      inHunk = true;
      lines.push({ kind: 'hunk', text: raw });
      continue;
    }
    if (!inHunk) continue;
    const mark = raw[0];
    const text = raw.slice(1);
    if (mark === '+') lines.push({ kind: 'add', text });
    else if (mark === '-') lines.push({ kind: 'remove', text });
    else if (mark === ' ') lines.push({ kind: 'context', text });
  }
  return lines;
}

function DiffView({ diff }: { diff: string }) {
  const { token } = theme.useToken();
  const lines = parseDiff(diff);
  if (lines.length === 0) {
    return <Typography.Text type="secondary">该提交没有改动这个角色的记忆文件。</Typography.Text>;
  }
  const lineStyle: CSSProperties = {
    padding: '0 12px',
    borderLeft: '3px solid transparent',
    fontFamily: token.fontFamilyCode,
    fontSize: 12,
    lineHeight: 1.8,
    whiteSpace: 'pre-wrap',
    wordBreak: 'break-word',
  };
  const kindStyle: Record<DiffLine['kind'], CSSProperties> = {
    hunk: { color: token.colorTextTertiary, background: token.colorFillTertiary },
    add: { background: token.colorSuccessBg, borderLeftColor: token.colorSuccess },
    remove: { background: token.colorErrorBg, borderLeftColor: token.colorError },
    context: {},
  };
  const prefix: Record<DiffLine['kind'], string> = { hunk: '', add: '+ ', remove: '- ', context: '  ' };
  return (
    <div
      style={{
        border: `1px solid ${token.colorBorderSecondary}`,
        borderRadius: token.borderRadiusLG,
        overflow: 'hidden',
      }}
    >
      {lines.map((line, index) => (
        <div key={index} style={{ ...lineStyle, ...kindStyle[line.kind] }}>
          {prefix[line.kind]}
          {line.text}
        </div>
      ))}
    </div>
  );
}

interface MemoryChangeHistoryProps {
  projectId: string;
  role: AgentRole;
  canRollback: boolean;
  // Commit of the rollback in flight, to mark its button as busy.
  rollingBackCommit?: string;
  onRollback: (commit: string) => void;
}

export function MemoryChangeHistory({
  projectId,
  role,
  canRollback,
  rollingBackCommit,
  onRollback,
}: MemoryChangeHistoryProps) {
  const [diffCommit, setDiffCommit] = useState<string | null>(null);
  // Pages are dropped as soon as the list stops observing them, so switching
  // roles or leaving the section brings the history back to its first page.
  const historyQuery = useInfiniteQuery({
    queryKey: ['agent-memory-changes', projectId, role],
    queryFn: ({ pageParam }) => api.listMemoryChanges(projectId, role, PAGE_SIZE, pageParam),
    initialPageParam: 0,
    getNextPageParam: (last, all) => {
      const loaded = all.reduce((count, page) => count + page.items.length, 0);
      return loaded < last.total ? loaded : undefined;
    },
    gcTime: 0,
  });
  const diffQuery = useQuery({
    queryKey: ['agent-memory-change-diff', projectId, role, diffCommit],
    queryFn: () => api.getMemoryChangeDiff(projectId, role, diffCommit ?? ''),
    enabled: diffCommit !== null,
  });
  const items = historyQuery.data?.pages.flatMap((page) => page.items) ?? [];
  const total = historyQuery.data?.pages[0]?.total ?? 0;
  const shown: AgentMemoryChange | undefined = items.find((c) => c.git_commit === diffCommit);

  const renderItem = (c: AgentMemoryChange) => {
    const actions: ReactNode[] = [];
    if (c.git_commit) {
      actions.push(
        <Button key="diff" size="small" icon={<DiffOutlined />} onClick={() => setDiffCommit(c.git_commit)}>
          查看变更
        </Button>,
      );
    }
    if (canRollback && c.git_commit) {
      actions.push(
        <Popconfirm key="rb" title={`确定回滚提交 ${c.git_commit} 吗？`} onConfirm={() => onRollback(c.git_commit)}>
          <Button size="small" icon={<RollbackOutlined />} loading={rollingBackCommit === c.git_commit}>
            回滚
          </Button>
        </Popconfirm>,
      );
    }
    return (
      <List.Item actions={actions}>
        <List.Item.Meta
          title={
            <Space size={8} wrap>
              <Tag style={{ marginInlineEnd: 0 }}>{c.git_commit || 'init'}</Tag>
              <span>{c.summary}</span>
            </Space>
          }
          description={`${c.actor} · ${formatTime(c.created_at)}`}
        />
      </List.Item>
    );
  };

  return (
    <>
      <Card size="small" title="变更历史">
        {historyQuery.isError ? (
          <Alert type="error" showIcon message={errorText(historyQuery.error, '变更历史加载失败')} />
        ) : (
          <List
            size="small"
            loading={historyQuery.isLoading}
            rowKey="id"
            dataSource={items}
            locale={{ emptyText: '还没有变更记录' }}
            renderItem={renderItem}
            footer={
              historyQuery.hasNextPage ? (
                <div style={{ textAlign: 'center' }}>
                  <Button
                    type="link"
                    loading={historyQuery.isFetchingNextPage}
                    onClick={() => historyQuery.fetchNextPage()}
                  >
                    查看更多（还有 {total - items.length} 条）
                  </Button>
                </div>
              ) : null
            }
          />
        )}
      </Card>
      <Drawer
        title={
          <Space size={8}>
            <span>变更对比</span>
            {shown && <Tag style={{ marginInlineEnd: 0 }}>{shown.git_commit}</Tag>}
          </Space>
        }
        open={diffCommit !== null}
        width="min(760px, 100vw)"
        onClose={() => setDiffCommit(null)}
      >
        {shown && (
          <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
            {shown.summary} · {shown.actor} · {formatTime(shown.created_at)}
          </Typography.Paragraph>
        )}
        {diffQuery.isError ? (
          <Alert type="error" showIcon message={errorText(diffQuery.error, '变更对比加载失败')} />
        ) : diffQuery.data ? (
          <DiffView diff={diffQuery.data.diff} />
        ) : (
          <div style={{ padding: 24, textAlign: 'center' }}>
            <Spin />
          </div>
        )}
      </Drawer>
    </>
  );
}
