import { CopyOutlined, DeleteOutlined, ReloadOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Alert, Button, Descriptions, Drawer, Empty, Input, Popconfirm, Space, Tag, Typography, message } from 'antd';
import { useEffect, useMemo, useState } from 'react';
import { api } from '../api/client';
import type { IMDebugEntry } from '../types/domain';

function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const p = (n: number) => String(n).padStart(2, '0');
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

function conversationLabel(item: IMDebugEntry): string {
  if (item.conversation_type === 'direct') return item.conversation_title || '单聊';
  if (item.conversation_title) return item.conversation_title;
  if (item.conversation_type === 'group') return '群聊';
  return item.conversation_id || '未知会话';
}

function preview(item: IMDebugEntry): string {
  if (item.text) return item.text;
  if (item.error) return item.error;
  return item.msg_type || '(空消息)';
}

function prettyRaw(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

export function IMAccountDebug({
  projectId,
  accountId,
  title,
  onClose,
}: {
  projectId: string;
  accountId: string;
  title: string;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const [keyword, setKeyword] = useState('');
  const [selectedId, setSelectedId] = useState<number | null>(null);
  const queryKey = ['im-account-debug', projectId, accountId];
  const { data, isFetching, isError, refetch } = useQuery({
    queryKey,
    queryFn: () => api.listIMAccountDebug(projectId, accountId),
    refetchInterval: 2000,
  });
  const items = data?.items ?? [];
  const visible = useMemo(() => {
    const needle = keyword.trim().toLowerCase();
    if (!needle) return items;
    return items.filter((m) =>
      `${m.text ?? ''} ${m.sender_name ?? ''} ${m.msg_id ?? ''} ${m.account_id ?? ''} ${m.conversation_title ?? ''} ${m.conversation_id ?? ''} ${m.error ?? ''}`
        .toLowerCase()
        .includes(needle),
    );
  }, [items, keyword]);
  const selected = items.find((m) => m.id === selectedId) ?? null;

  useEffect(() => {
    if (visible.length === 0) {
      setSelectedId(null);
      return;
    }
    if (selectedId == null || !visible.some((m) => m.id === selectedId)) {
      setSelectedId(visible[0].id);
    }
  }, [visible, selectedId]);

  const clearMut = useMutation({
    mutationFn: () => api.clearIMAccountDebug(projectId, accountId),
    onSuccess: () => {
      message.success('已清空调试记录');
      setSelectedId(null);
      qc.invalidateQueries({ queryKey });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const copyRaw = (item: IMDebugEntry) => {
    navigator.clipboard?.writeText(prettyRaw(item.raw)).then(
      () => message.success('已复制脱敏报文'),
      () => message.error('复制失败'),
    );
  };

  return (
    <Drawer
      title={title}
      open
      onClose={onClose}
      width="min(1040px, 100vw)"
      destroyOnClose
      styles={{ body: { display: 'flex', flexDirection: 'column', overflow: 'hidden', paddingTop: 12 } }}
    >
      <Typography.Paragraph type="secondary" style={{ marginBottom: 8 }}>
        查看这个机器人的近期回调和脱敏消息。进程重启后记录清空。
      </Typography.Paragraph>
      <Space wrap style={{ marginBottom: 8 }}>
        <Input.Search
          allowClear
          placeholder="搜索内容 / 发送人 / 会话 / 账号"
          style={{ width: 280 }}
          onChange={(e) => setKeyword(e.target.value)}
          onSearch={setKeyword}
        />
        <Button icon={<ReloadOutlined />} loading={isFetching} onClick={() => refetch()}>
          刷新
        </Button>
        <Popconfirm title="清空这个机器人的调试记录？" onConfirm={() => clearMut.mutate()}>
          <Button aria-label="清空" icon={<DeleteOutlined />} loading={clearMut.isPending}>
            清空
          </Button>
        </Popconfirm>
        <Typography.Text type="secondary">{items.length} 条</Typography.Text>
      </Space>
      {isError && <Alert type="error" message="无法读取调试记录" />}
      {data?.dispatcher_model_blocked && (
        <Alert type="warning" showIcon message="有消息等待调度模型配置" description="配置调度模型及其 API 密钥后，系统会自动重试。" />
      )}
      <div style={{ display: 'flex', gap: 12, flex: 1, minHeight: 0, flexWrap: 'wrap' }}>
        <div
          style={{
            flex: '1 1 320px',
            minWidth: 0,
            maxHeight: '100%',
            overflow: 'auto',
            border: '1px solid var(--niuma-border)',
            borderRadius: 8,
          }}
        >
          {visible.length === 0 ? (
            <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="还没有收到消息" style={{ padding: 24 }} />
          ) : (
            visible.map((m) => (
              <button
                key={m.id}
                type="button"
                onClick={() => setSelectedId(m.id)}
                style={{
                  display: 'block',
                  width: '100%',
                  textAlign: 'left',
                  border: 'none',
                  borderBottom: '1px solid var(--niuma-border)',
                  background: m.id === selectedId ? 'var(--niuma-surface-subtle)' : 'transparent',
                  padding: '8px 10px',
                  cursor: 'pointer',
                }}
              >
                <Space size={4} wrap>
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    {formatTime(m.received_at)}
                  </Typography.Text>
                  <Tag style={{ marginInlineEnd: 0 }}>{m.source === 'stream' ? 'Stream' : 'HTTP'}</Tag>
                  {!m.ok && (
                    <Tag color="error" style={{ marginInlineEnd: 0 }}>
                      未受理
                    </Tag>
                  )}
                  {m.duplicate && (
                    <Tag color="volcano" style={{ marginInlineEnd: 0 }}>
                      重复
                    </Tag>
                  )}
                </Space>
                <div style={{ fontSize: 13, marginTop: 2 }}>
                  <Typography.Text strong>{conversationLabel(m)}</Typography.Text>
                  {m.sender_name ? (
                    <Typography.Text type="secondary" style={{ marginLeft: 6 }}>
                      {m.sender_name}
                    </Typography.Text>
                  ) : null}
                </div>
                <Typography.Paragraph ellipsis={{ rows: 2 }} style={{ marginBottom: 0, fontSize: 12 }} type="secondary">
                  {preview(m)}
                </Typography.Paragraph>
              </button>
            ))
          )}
        </div>
        <div style={{ flex: '1 1 360px', minWidth: 0, overflow: 'auto' }}>
          {selected ? <DebugDetail item={selected} onCopy={() => copyRaw(selected)} /> : (
            <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="选择一条消息查看详情" />
          )}
        </div>
      </div>
    </Drawer>
  );
}

function DebugDetail({ item, onCopy }: { item: IMDebugEntry; onCopy: () => void }) {
  return (
    <div>
      {!item.ok && item.error ? <Alert type="error" showIcon message={item.error} style={{ marginBottom: 8 }} /> : null}
      <Descriptions
        size="small"
        column={1}
        bordered
        labelStyle={{ width: 120 }}
        items={[
          { key: 'time', label: '收到时间', children: formatTime(item.received_at) },
          { key: 'src', label: '来源', children: item.source === 'stream' ? 'Stream 长连接' : 'HTTP 回调' },
          { key: 'conv', label: '会话', children: `${conversationLabel(item)}${item.conversation_id ? `（${item.conversation_id}）` : ''}` },
          { key: 'sender', label: '发送者', children: `${item.sender_name || '-'}  ${item.sender_id || ''}` },
          { key: 'msg', label: 'msgId', children: item.msg_id || '-' },
          { key: 'type', label: '类型', children: item.msg_type || '-' },
          { key: 'at', label: '@机器人', children: item.mentions_bot ? '是' : '否' },
          { key: 'text', label: '正文', children: item.text || '-' },
        ]}
      />
      {item.raw && <>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', margin: '12px 0 6px' }}>
        <Typography.Text strong>脱敏报文</Typography.Text>
        <Button size="small" icon={<CopyOutlined />} onClick={onCopy}>
          复制
        </Button>
      </div>
      {item.raw_truncated ? (
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          报文超过 32KB，已截断。
        </Typography.Text>
      ) : null}
      <pre
        style={{
          margin: 0,
          padding: 12,
          maxHeight: 420,
          overflow: 'auto',
          fontSize: 12,
          lineHeight: 1.5,
          whiteSpace: 'pre-wrap',
          wordBreak: 'break-word',
          background: 'var(--niuma-surface-subtle)',
          border: '1px solid var(--niuma-border)',
          borderRadius: 8,
        }}
      >
        {item.raw ? prettyRaw(item.raw) : '无原文'}
      </pre>
      </>}
    </div>
  );
}
