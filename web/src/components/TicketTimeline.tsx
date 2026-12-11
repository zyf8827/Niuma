import { DownOutlined, ExpandAltOutlined, RightOutlined, ShrinkOutlined } from '@ant-design/icons';
import { Button, Card, Space, Tag, Timeline, Typography } from 'antd';
import { useMemo, useState, type ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { projectSectionPath } from '../layouts/projectSections';
import { normalizeModelText } from '../utils/normalizeText';
import { IssueKindTag, TicketStatusTag } from './TicketBadges';
import type { IssueKind, TicketEvent, TicketStatus } from '../types/domain';

type Payload = Record<string, unknown>;

// Raw payloads stay hidden until the reader expands an event; what is shown by default
// is derived here, in the same spirit as the run records in AgentExecutionRecords.
interface Description {
  label: string;
  color: string;
  // antd only styles these four timeline dots; anything else is read as a CSS color.
  dot: 'blue' | 'red' | 'green' | 'gray';
  actor: string;
  summary: ReactNode;
  details?: ReactNode;
}

const eventMeta: Record<string, { label: string; color: string; dot: Description['dot'] }> = {
  im_delivery_confirmed: { label: 'IM 投递', color: 'green', dot: 'green' },
  im_message: { label: 'IM 消息', color: 'blue', dot: 'blue' },
  web_question: { label: '网页提问', color: 'blue', dot: 'blue' },
  supplement_received: { label: '收到补充材料', color: 'blue', dot: 'blue' },
  symptom_revised: { label: '问题描述更新', color: 'blue', dot: 'blue' },
  finding_proposed: { label: '内部研判', color: 'cyan', dot: 'blue' },
  finding_published: { label: '发布问题研判', color: 'green', dot: 'green' },
  duplicate_linked: { label: '关联工单', color: 'purple', dot: 'blue' },
  duplicate_unlinked: { label: '撤销关联', color: 'purple', dot: 'blue' },
  kb_recurrence_review_required: { label: '知识条目待复核', color: 'orange', dot: 'red' },
  kb_recurrence_reviewed: { label: '提交知识复核', color: 'gold', dot: 'blue' },
  status_changed: { label: '状态变更', color: 'geekblue', dot: 'blue' },
  agent_note: { label: 'Agent 排查笔记', color: 'cyan', dot: 'blue' },
  agent_report: { label: 'Agent 回复', color: 'purple', dot: 'blue' },
  summary_updated: { label: '摘要更新', color: 'default', dot: 'gray' },
  tech_assist_requested: { label: '请求技术协助', color: 'orange', dot: 'blue' },
  tech_assist_replied: { label: '协作补充', color: 'green', dot: 'green' },
  conclusion_set: { label: '结论更新', color: 'green', dot: 'blue' },
  human_relay_sent: { label: '人工代发回复', color: 'magenta', dot: 'green' },
  issue_fixed: { label: '已标记修复', color: 'green', dot: 'green' },
  kb_curated: { label: '知识库沉淀', color: 'gold', dot: 'blue' },
  notification_sent: { label: '通知已发送', color: 'default', dot: 'gray' },
  agent_budget_exhausted: { label: 'Agent 预算耗尽', color: 'red', dot: 'red' },
  agent_run_unavailable: { label: 'Agent 暂不可用', color: 'red', dot: 'red' },
  agent_outcome_missing: { label: '智能体未提交结论', color: 'orange', dot: 'red' },
};

const resolutionLabels: Record<string, string> = {
  resolved: '已解决',
  unresolved: '未解决',
  duplicate: '重复工单',
  invalid: '无需处理',
  fixed: '已修复',
  manual: '人工关闭',
  reporter_confirmed: '提问人已确认解决',
  auto_closed: '已答复后自动归档',
  waiting_info_timeout: '未解决 · 等待补充超时',
};

export function resolutionLabel(value?: unknown): string {
  return typeof value === 'string' ? (resolutionLabels[value] ?? value) : '';
}

// Reasons that are identifiers rather than free text; anything else is shown as written.
const statusReasonLabels: Record<string, string> = {
  dingtalk_dispatcher_created: 'IM 调度建单',
  'ticket created': '创建工单',
  auto_closed: '超时自动关闭',
  waiting_info_timeout: '等待补充超时',
  tech_assist_timeout: '技术协助超时',
};

const humanActionLabels: Record<string, string> = {
  mark_resolved: '标记已解决',
  reporter_confirmed: '提问人确认解决',
  takeover: '转为人工处理',
  claim: '人工认领',
  reopen: '重开工单',
  return_to_ai: '交回智能体继续处理',
};

const agentActorLabels: Record<string, string> = {
  ticket: '工单 Agent',
  dispatcher: '调度 Agent',
  curator: '总结 Agent',
};

const confidenceMeta: Record<string, { label: string; color: string }> = {
  high: { label: '高置信', color: 'success' },
  medium: { label: '中置信', color: 'gold' },
  low: { label: '低置信', color: 'warning' },
};

const evidenceTypeLabels: Record<string, string> = {
  code: '代码',
  log: '日志',
  kb: '知识库',
  sql: '数据查询',
  ticket: '历史工单',
  tech_assist: '技术协助',
  media: '附件',
};

const kbActionMeta: Record<string, { label: string; color: string }> = {
  ADD: { label: '新增', color: 'green' },
  UPDATE: { label: '更新', color: 'blue' },
  DELETE: { label: '删除', color: 'red' },
  NOOP: { label: '无操作', color: 'default' },
};

const notificationKindLabels: Record<string, string> = {
  escalation: '转人工',
  ticket_created: '建单',
  tech_assist: '技术协助',
  issue_confirmed: '缺陷已确认',
};

const notificationLevelLabels: Record<string, string> = {
  initial: '首次通知',
  project: '项目工单通知',
  remind: '催办提醒',
  timeout: '等待超时',
  fixed: '标记修复后',
};

const stopReasonLabels: Record<string, string> = {
  budget_steps: '达到步数上限',
  budget_tokens: '达到 Token 上限',
  budget_time: '达到时长上限',
};

const handoffStatusLabels: Record<string, string> = {
  partial_response: '模型只返回了部分交接内容，已补入可用执行记录',
  invalid_response: '模型未返回可用交接内容，已保留可用执行记录',
  timeout: '交接模型调用超时，已保留可用执行记录',
  model_error: '交接模型调用失败，已保留可用执行记录',
  model_unavailable: '交接模型不可用，已保留可用执行记录',
};

export function formatTimelineTime(value?: string): string {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
}

export function attachmentDisplayName(name: string): string {
  return name.replace(/^file_[0-9A-Z]{26}_/, '');
}

function isRecord(value: unknown): value is Payload {
  return !!value && typeof value === 'object' && !Array.isArray(value);
}

function payloadOf(ev: TicketEvent): Payload {
  return isRecord(ev.payload) ? ev.payload : {};
}

function textOf(value: unknown): string {
  return typeof value === 'string' ? normalizeModelText(value).trim() : '';
}

function textList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((item): item is string => typeof item === 'string')
    .map((item) => normalizeModelText(item).trim())
    .filter((item) => item !== '');
}

function numberOf(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function truncateLine(text: string, maxLen: number): string {
  const single = text.replace(/\s+/g, ' ').trim();
  return single.length <= maxLen ? single : `${single.slice(0, maxLen)}…`;
}

function actorLabel(ev: TicketEvent, p: Payload): string {
  const colon = ev.actor.indexOf(':');
  const kind = colon < 0 ? ev.actor : ev.actor.slice(0, colon);
  const id = colon < 0 ? '' : ev.actor.slice(colon + 1);
  switch (kind) {
    case 'human':
      return textOf(p.user_name) || id || '人工';
    case 'agent':
      return agentActorLabels[id] ?? (id ? `${id} Agent` : 'Agent');
    case 'im':
      return textOf(p.sender_name) || 'IM 用户';
    case 'system':
      return '系统';
    default:
      return kind || '系统';
  }
}

function Headline({ children, tone }: { children: ReactNode; tone?: 'danger' | 'warning' }) {
  return (
    <Typography.Text strong type={tone} style={{ display: 'block' }}>
      {children}
    </Typography.Text>
  );
}

// Long free text is clamped with its own "展开" link so one verbose entry cannot dominate the list.
function Quote({ children }: { children: string }) {
  return (
    <Typography.Paragraph
      ellipsis={{ rows: 6, expandable: true, symbol: '展开' }}
      style={{
        margin: '4px 0 0',
        paddingInlineStart: 10,
        borderInlineStart: '3px solid var(--niuma-border)',
        whiteSpace: 'pre-wrap',
        overflowWrap: 'anywhere',
      }}
    >
      {children}
    </Typography.Paragraph>
  );
}

function Bullets({ items, limit }: { items: string[]; limit?: number }) {
  const shown = limit && items.length > limit ? items.slice(0, limit) : items;
  const hidden = items.length - shown.length;
  return (
    <ul style={{ paddingLeft: 18, margin: '4px 0 0' }}>
      {shown.map((item, index) => (
        <li key={index} style={{ marginBottom: 2, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
          {item}
        </li>
      ))}
      {hidden > 0 ? (
        <li style={{ color: 'var(--niuma-muted)', listStyle: 'none' }}>
          另有 {hidden} 条，展开查看
        </li>
      ) : null}
    </ul>
  );
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <Typography.Text type="secondary" style={{ fontSize: 11.5 }}>
        {label}
      </Typography.Text>
      <div style={{ marginTop: 2, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{children}</div>
    </div>
  );
}

function EvidenceList({ items }: { items: Payload[] }) {
  return (
    <ul style={{ paddingLeft: 18, margin: 0 }}>
      {items.map((item, index) => {
        const repo = textOf(item.repo);
        const path = textOf(item.path);
        const lines = textOf(item.lines);
        const commit = textOf(item.commit);
        const fileId = textOf(item.file_id);
        const source = textOf(item.source);
        const type = textOf(item.type);
        const excerpt = textOf(item.excerpt);
        return (
          <li key={index} style={{ marginBottom: 6 }}>
            <Space wrap size={4}>
              <Tag style={{ marginInlineEnd: 0 }}>{evidenceTypeLabels[type] ?? (type || '证据')}</Tag>
              {repo ? (
                <Tag className="niuma-tag-wrap" style={{ marginInlineEnd: 0 }}>
                  {repo}/{path}
                  {lines ? `:${lines}` : ''}
                  {commit ? `@${commit}` : ''}
                </Tag>
              ) : null}
              {fileId ? (
                <Tag className="niuma-tag-wrap" style={{ marginInlineEnd: 0 }}>
                  file:{fileId}
                  {lines ? ` (${lines})` : ''}
                </Tag>
              ) : null}
              {!repo && !fileId && (path || source) ? (
                <Tag className="niuma-tag-wrap" style={{ marginInlineEnd: 0 }}>{path || source}</Tag>
              ) : null}
            </Space>
            {excerpt ? (
              <div style={{ color: 'var(--niuma-muted)', fontSize: 12, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', marginTop: 2 }}>
                {excerpt}
              </div>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}

function describeStatusChange(p: Payload): Pick<Description, 'summary' | 'details'> {
  const to = textOf(p.to);
  const from = textOf(p.from);
  const reason = textOf(p.reason);
  const action = textOf(p.action);
  const collab = isRecord(p.human_collaboration) ? p.human_collaboration : {};
  const posts = numberOf(collab.posts) ?? 0;
  const attachments = numberOf(collab.attachments) ?? 0;
  const conclusion = textOf(p.human_conclusion_md);

  const notes: string[] = [];
  if (action === 'close') notes.push(`处理结果：${resolutionLabel(p.resolution) || '未记录'}`);
  if (reason) notes.push(statusReasonLabels[reason] ?? reason);
  else if (humanActionLabels[action]) notes.push(humanActionLabels[action]);
  if (action === 'return_to_ai') notes.push(`人工期间补充 ${posts} 条，附件 ${attachments} 个`);

  const moved = from !== '' && from !== to;
  const details =
    p.handling_mode || conclusion ? (
      <>
        {p.handling_mode ? (
          <Field label="处理模式">{p.handling_mode === 'human' ? '人工处理，智能体停止回复' : '智能体处理'}</Field>
        ) : null}
        {conclusion ? <Field label="人工结论">{conclusion}</Field> : null}
      </>
    ) : undefined;

  return {
    summary: (
      <Space wrap size={6}>
        {moved ? (
          <>
            <TicketStatusTag status={from as TicketStatus} />
            <span>→</span>
          </>
        ) : null}
        <TicketStatusTag status={to as TicketStatus} />
        {notes.map((note, index) => (
          <Typography.Text key={index} type="secondary">
            {note}
          </Typography.Text>
        ))}
      </Space>
    ),
    details,
  };
}

function describeConclusion(p: Payload, actor: string): Description {
  const humanConclusion = textOf(p.human_conclusion_md);
  if (textOf(p.kind) === 'human' || (!textOf(p.summary) && humanConclusion)) {
    return {
      label: '人工结论',
      color: 'green',
      dot: 'green',
      actor,
      summary: (
        <>
          <Headline>更新人工结论</Headline>
          <Quote>{humanConclusion}</Quote>
        </>
      ),
    };
  }
  const evidence = Array.isArray(p.evidence) ? p.evidence.filter(isRecord) : [];
  const facts = textList(p.verified_facts);
  const gaps = textList(p.unverified_gaps);
  const confidence = confidenceMeta[textOf(p.confidence)];
  const rootCause = textOf(p.root_cause);
  const solution = textOf(p.solution_tech);
  const advice = textOf(p.user_advice);
  return {
    label: '提交结论',
    color: 'green',
    dot: 'blue',
    actor,
    summary: (
      <>
        <Headline>提交排查结论</Headline>
        <Quote>{textOf(p.summary) || '（无摘要）'}</Quote>
        <Space wrap size={4} style={{ marginTop: 6 }}>
          <IssueKindTag kind={textOf(p.issue_kind) as IssueKind} />
          {confidence ? (
            <Tag color={confidence.color} style={{ marginInlineEnd: 0 }}>
              {confidence.label}
            </Tag>
          ) : null}
          <Tag style={{ marginInlineEnd: 0 }}>证据 {evidence.length} 条</Tag>
        </Space>
      </>
    ),
    details: (
      <>
        {rootCause ? <Field label="根因">{rootCause}</Field> : null}
        {solution ? <Field label="技术处理方案">{solution}</Field> : null}
        {advice ? <Field label="给提问人的回复">{advice}</Field> : null}
        {facts.length > 0 ? (
          <Field label="已核实事实">
            <Bullets items={facts} />
          </Field>
        ) : null}
        {gaps.length > 0 ? (
          <Field label="未验证的缺口">
            <Bullets items={gaps} />
          </Field>
        ) : null}
        {evidence.length > 0 ? (
          <Field label="证据">
            <EvidenceList items={evidence} />
          </Field>
        ) : null}
      </>
    ),
  };
}

function describeEvent(ev: TicketEvent, projectId: string, expiredFiles: ReadonlySet<string>): Description {
  const p = payloadOf(ev);
  const meta = eventMeta[ev.type] ?? { label: ev.type || '未知事件', color: 'default', dot: 'blue' as const };
  const base = { label: meta.label, color: meta.color, dot: meta.dot, actor: actorLabel(ev, p) };

  switch (ev.type) {
    case 'im_delivery_confirmed':
      return { ...base, summary: <Headline>原 IM 平台已确认发送</Headline> };

    case 'im_message':
      return { ...base, summary: <Quote>{textOf(p.text) || '（无文字内容）'}</Quote> };

    case 'web_question':
    case 'supplement_received':
      return { ...base, summary: <Quote>{textOf(p.content_md) || textOf(p.text) || '已收到附件'}</Quote> };
    case 'symptom_revised':
      return {
        ...base,
        summary: <Quote>{textOf(p.after)}</Quote>,
        details: textOf(p.before) ? <Field label="此前描述">{textOf(p.before)}</Field> : undefined,
      };
    case 'finding_proposed':
      return { ...base, summary: <Quote>{textOf(p.finding)}</Quote> };
    case 'finding_published':
      return { ...base, summary: <Quote>{textOf(p.public_text)}</Quote> };
    case 'duplicate_linked':
    case 'duplicate_unlinked':
    case 'kb_recurrence_reviewed':
      return { ...base, summary: <Quote>{textOf(p.reason)}</Quote> };

    case 'status_changed':
      return { ...base, ...describeStatusChange(p) };

    case 'agent_note':
      return { ...base, summary: <Quote>{textOf(p.markdown) || '（空）'}</Quote> };

    case 'agent_report': {
      const questions = textList(p.questions);
      const why = textOf(p.why);
      if (questions.length > 0 || why) {
        return {
          ...base,
          label: '请求补充信息',
          color: 'gold',
          summary: (
            <>
              <Headline>向提问人请求补充信息</Headline>
              <Bullets items={questions} limit={3} />
            </>
          ),
          details: (
            <>
              {why ? <Field label="说明">{why}</Field> : null}
              {questions.length > 3 ? (
                <Field label="全部问题">
                  <Bullets items={questions} />
                </Field>
              ) : null}
            </>
          ),
        };
      }
      const facts = textList(p.verified_facts);
      return {
        ...base,
        label: '申请转人工',
        color: 'red',
        dot: 'red',
        summary: (
          <>
            <Headline tone="danger">申请转人工处理</Headline>
            {textOf(p.reason) ? <Quote>{textOf(p.reason)}</Quote> : null}
          </>
        ),
        details: facts.length > 0 ? (
          <Field label="已核实事实">
            <Bullets items={facts} />
          </Field>
        ) : undefined,
      };
    }

    case 'summary_updated':
      return {
        ...base,
        summary: (
          <>
            <Headline>更新工单摘要</Headline>
            <Quote>{textOf(p.summary) || '（空）'}</Quote>
          </>
        ),
      };

    case 'tech_assist_requested': {
      const questions = textList(p.questions);
      const files = textList(p.needed_files);
      const facts = textList(p.verified_facts);
      const prompt = textOf(p.prompt);
      const hasDetails = files.length > 0 || facts.length > 0 || (prompt !== '' && prompt !== questions.join('；'));
      return {
        ...base,
        summary: (
          <>
            <Headline>请技术人员协助补充内部信息</Headline>
            <Bullets items={questions} limit={3} />
          </>
        ),
        details: hasDetails ? (
          <>
            {files.length > 0 ? (
              <Field label="需要的文件">
                <Bullets items={files} />
              </Field>
            ) : null}
            {facts.length > 0 ? (
              <Field label="已核实事实">
                <Bullets items={facts} />
              </Field>
            ) : null}
            {prompt !== '' && prompt !== questions.join('；') ? <Field label="给技术人员的说明">{prompt}</Field> : null}
            {questions.length > 3 ? (
              <Field label="全部问题">
                <Bullets items={questions} />
              </Field>
            ) : null}
          </>
        ) : undefined,
      };
    }

    case 'tech_assist_replied': {
      const content = textOf(p.content_md);
      const files = textList(p.files);
      const resumes = p.resumes_agent === true;
      return {
        ...base,
        summary: (
          <>
            {content ? (
              <Quote>{content}</Quote>
            ) : (
              <Typography.Text type="secondary" style={{ display: 'block', marginTop: 4 }}>
                {files.length > 0 ? `补充了 ${files.length} 个附件` : '未填写补充内容'}
              </Typography.Text>
            )}
            {files.length > 0 ? (
              <Space wrap size={4} style={{ marginTop: 6 }}>
                {files.map((name, index) => (
                  <Tag key={`${name}-${index}`} style={{ marginInlineEnd: 0 }}>
                    {attachmentDisplayName(name)}
                    {expiredFiles.has(name) && '（已过期）'}
                  </Tag>
                ))}
              </Space>
            ) : null}
            <Tag color={resumes ? 'processing' : 'default'} style={{ marginTop: 6, marginInlineEnd: 0 }}>
              {resumes ? '已唤醒智能体继续排查' : '暂存，交回智能体时一并处理'}
            </Tag>
          </>
        ),
      };
    }

    case 'conclusion_set':
      return describeConclusion(p, base.actor);

    case 'human_relay_sent': {
      const target = textOf(p.conversation_type) === 'direct' ? '原单聊' : '原群聊';
      return {
        ...base,
        summary: (
          <>
            <Headline>代发回复到{target}</Headline>
            <Quote>{textOf(p.content) || '（空）'}</Quote>
          </>
        ),
      };
    }

    case 'issue_fixed': {
      const version = textOf(p.fixed_version);
      const fixRef = textOf(p.fix_ref);
      const note = textOf(p.note_md);
      return {
        ...base,
        summary: (
          <Space wrap size={6}>
            <Typography.Text strong>标记已修复</Typography.Text>
            {version ? <Tag color="green" style={{ marginInlineEnd: 0 }}>{`解决版本 ${version}`}</Tag> : null}
            {fixRef ? <Typography.Text type="secondary">{fixRef}</Typography.Text> : null}
          </Space>
        ),
        details: note || p.notify_reporter ? (
          <>
            {note ? <Field label="修复说明">{note}</Field> : null}
            {p.notify_reporter ? <Field label="通知">{p.notify_reporter === true ? '已请求通过项目通知渠道发送修复通知' : '未通知提问人'}</Field> : null}
          </>
        ) : undefined,
      };
    }

    case 'kb_curated': {
      const docLink = (path: string) => (
        <Link to={`${projectSectionPath(projectId, 'knowledge')}?${new URLSearchParams({ doc: path })}`}>
          {path}
        </Link>
      );
      const path = textOf(p.path);
      if (path) {
        return {
          ...base,
          summary: (
            <>
              <Headline>{p.changed === true ? '已补充复发知识' : '已复盘，正文无新增事实'}</Headline>
              {docLink(path)}
            </>
          ),
        };
      }
      const actions = (Array.isArray(p.actions) ? p.actions : [])
        .filter(isRecord)
        .map((action) => ({ op: textOf(action.op).toUpperCase(), path: textOf(action.path), reason: textOf(action.reason) }));
      const writes = actions.filter((action) => action.path !== '');
      const skipped = actions.filter((action) => action.path === '' && action.reason !== '');
      const notes = writes.filter((action) => action.reason).map((action) => `${action.path} · ${action.reason}`);
      return {
        ...base,
        summary: (
          <>
            <Headline>
              {writes.length > 0 ? `沉淀知识库条目 ${writes.length} 项` : skipped.length > 0 ? '本次未沉淀知识' : '未产生知识库变更'}
            </Headline>
            {writes.length > 0 && (
              <ul style={{ paddingLeft: 18, margin: 0 }}>
                {writes.map((action, index) => (
                  <li key={index} style={{ marginBottom: 4, overflowWrap: 'anywhere' }}>
                    <Tag color={kbActionMeta[action.op]?.color ?? 'default'} style={{ marginInlineEnd: 6 }}>
                      {kbActionMeta[action.op]?.label ?? action.op}
                    </Tag>
                    {action.op === 'DELETE' ? <Typography.Text code>{action.path}</Typography.Text> : docLink(action.path)}
                  </li>
                ))}
              </ul>
            )}
          </>
        ),
        details: (
          <>
            {notes.length > 0 && <Field label="变更说明"><Bullets items={notes} /></Field>}
            {skipped.length > 0 && (
              <Field label={writes.length > 0 ? '跳过的条目' : '未沉淀原因'}>
                <Bullets items={skipped.map((action) => action.reason)} />
              </Field>
            )}
          </>
        ),
      };
    }

    case 'notification_sent': {
      const kind = textOf(p.kind);
      const level = textOf(p.level);
      const sent = numberOf(p.sent) ?? 0;
      return {
        ...base,
        summary: (
          <Headline>
            已发送{notificationKindLabels[kind] ?? kind}通知
            {sent > 0 ? ` · ${sent} 个渠道` : ''}
          </Headline>
        ),
        details: level ? <Field label="触发原因">{notificationLevelLabels[level] ?? level}</Field> : undefined,
      };
    }

    case 'agent_budget_exhausted': {
      const used = numberOf(p.used_tokens);
      const max = numberOf(p.max_tokens);
      const stopReason = textOf(p.stop_reason);
      const scope = textOf(p.scope);
      const phenomenon = textOf(p.phenomenon);
      const checks = textOf(p.checks);
      const result = textOf(p.result);
      const gaps = textOf(p.gaps);
      const nextStep = textOf(p.next_step);
      const handoffStatus = handoffStatusLabels[textOf(p.handoff_status)];
      const evidence = Array.isArray(p.evidence) ? p.evidence.filter(isRecord) : [];
      return {
        ...base,
        label: nextStep ? '排查阶段结论与交接' : base.label,
        summary: (
          <>
            <Headline tone="danger">{textOf(p.message) || '本轮排查达到预算上限，尚无可核验结论'}</Headline>
            {scope && !phenomenon ? <Quote>{scope}</Quote> : null}
          </>
        ),
        details: (
          <>
            {used !== null && max !== null ? (
              <Field label="Token 用量">{`已用 ${used.toLocaleString('zh-CN')} / 上限 ${max.toLocaleString('zh-CN')}`}</Field>
            ) : null}
            {stopReason ? <Field label="停止原因">{stopReasonLabels[stopReason] ?? stopReason}</Field> : null}
            {handoffStatus ? <Field label="交接生成状态">{handoffStatus}</Field> : null}
            {p.handoff_history_incomplete === true ? <Field label="记录范围">部分执行记录未能读取</Field> : null}
            {phenomenon ? <Field label="现象">{phenomenon}</Field> : null}
            {checks ? <Field label="已尝试的排查步骤">{checks}</Field> : null}
            {evidence.length > 0 ? <Field label="关键证据"><EvidenceList items={evidence} /></Field> : null}
            {phenomenon && evidence.length === 0 ? <Field label="关键证据">暂无可核验摘录</Field> : null}
            {result ? <Field label="阶段性结论或结果">{result}</Field> : null}
            {gaps ? <Field label={result ? '待核对事项' : '阶段判断与待核对事项'}>{gaps}</Field> : null}
            {nextStep ? <Field label="接手后优先处理">{nextStep}</Field> : null}
          </>
        ),
      };
    }

    case 'agent_run_unavailable':
      return {
        ...base,
        summary: <Headline tone="danger">{textOf(p.reason) || '工单 Agent 暂不可用'}</Headline>,
      };

    case 'agent_outcome_missing':
      return {
        ...base,
        summary: <Headline tone="warning">{textOf(p.message) || '智能体本轮未提交处理结论'}</Headline>,
      };

    default:
      return { ...base, summary: <Quote>{truncateLine(JSON.stringify(ev.payload), 200)}</Quote> };
  }
}

export function TicketHandoffCard({ event }: { event: TicketEvent }) {
  const result = textOf(event.payload.result);
  const gaps = textOf(event.payload.gaps);
  const nextStep = textOf(event.payload.next_step);
  const status = handoffStatusLabels[textOf(event.payload.handoff_status)];
  if (!result && !gaps && !nextStep) return null;
  return (
    <Card title="排查阶段结论与交接" extra={formatTimelineTime(event.created_at)}>
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        {status && <Typography.Text type="secondary">{status}</Typography.Text>}
        {result && <Field label="阶段性结论">{result}</Field>}
        {gaps && <Field label="待核对事项">{gaps}</Field>}
        {nextStep && <Field label="接手后优先处理">{nextStep}</Field>}
      </Space>
    </Card>
  );
}

const noExpiredFiles: readonly string[] = [];

export function TicketTimeline({
  events,
  projectId,
  expiredFiles = noExpiredFiles,
}: {
  events: TicketEvent[];
  projectId: string;
  // Attachments removed by the retention cleanup; the timeline keeps their names, marked as expired.
  expiredFiles?: readonly string[];
}) {
  const [expandedIds, setExpandedIds] = useState<Record<string, boolean>>({});
  const expired = useMemo(() => new Set(expiredFiles), [expiredFiles]);
  const described = useMemo(
    () => events.map((ev) => ({ ev, ...describeEvent(ev, projectId, expired) })),
    [events, projectId, expired],
  );
  const allExpanded = described.length > 0 && described.every((item) => !!expandedIds[item.ev.id]);

  const toggle = (id: string) => setExpandedIds((prev) => ({ ...prev, [id]: !prev[id] }));
  const toggleAll = () => {
    if (allExpanded) {
      setExpandedIds({});
      return;
    }
    setExpandedIds(Object.fromEntries(described.map((item) => [item.ev.id, true])));
  };

  return (
    <Space direction="vertical" size={4} style={{ width: '100%' }}>
      <div style={{ display: 'flex', justifyContent: 'flex-end' }}>
        <Button
          size="small"
          type="text"
          icon={allExpanded ? <ShrinkOutlined /> : <ExpandAltOutlined />}
          onClick={toggleAll}
        >
          {allExpanded ? '全部收起' : '全部展开'}
        </Button>
      </div>
      <Timeline
        items={described.map(({ ev, ...info }) => {
          const expanded = !!expandedIds[ev.id];
          return {
            color: info.dot,
            children: (
              <div className={`niuma-timeline-item ${expanded ? 'niuma-timeline-item--expanded' : ''}`}>
                <div
                  role="button"
                  tabIndex={0}
                  aria-expanded={expanded}
                  className="niuma-timeline-header"
                  onClick={() => toggle(ev.id)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' || e.key === ' ') {
                      e.preventDefault();
                      toggle(ev.id);
                    }
                  }}
                >
                  <Tag color={info.color} style={{ marginInlineEnd: 0 }}>
                    {info.label}
                  </Tag>
                  <span className="niuma-timeline-actor">{info.actor}</span>
                  <Typography.Text type="secondary" className="niuma-timeline-time">
                    {formatTimelineTime(ev.created_at)}
                  </Typography.Text>
                  <span className="niuma-timeline-chevron">
                    {expanded ? <DownOutlined style={{ fontSize: 10 }} /> : <RightOutlined style={{ fontSize: 10 }} />}
                  </span>
                </div>
                <div className="niuma-timeline-summary">{info.summary}</div>
                {expanded && (
                  <div className="niuma-run-detail-body">
                    {info.details}
                    <div>
                      <Typography.Text type="secondary" style={{ fontSize: 11.5 }}>
                        原始数据
                      </Typography.Text>
                      <pre className="niuma-run-detail-pre">{JSON.stringify(ev.payload, null, 2)}</pre>
                    </div>
                  </div>
                )}
              </div>
            ),
          };
        })}
      />
    </Space>
  );
}
