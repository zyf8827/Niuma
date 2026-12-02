import { ClockCircleOutlined, MessageOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { useParams } from 'react-router-dom';
import { PriorityTag, TicketStatusTag, ticketSourceLabel } from '../components/TicketBadges';
import type { PublicTicket, TicketFinding, TicketMilestone } from '../types/domain';
import { TicketSymptom } from '../components/TicketSymptom';
import './public-ticket.css';

const dateTime = new Intl.DateTimeFormat('zh-CN', {
  dateStyle: 'medium',
  timeStyle: 'short',
});

function visibleText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function formatWhen(value?: string): string {
  if (!value) return '';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? '' : dateTime.format(date);
}

function findingOf(finding: TicketFinding | string | undefined): { text: string; created_at?: string } | null {
  if (typeof finding === 'string') {
    const text = finding.trim();
    return text ? { text } : null;
  }
  if (!finding || typeof finding !== 'object') return null;
  const text = visibleText(finding.public_text) || visibleText(finding.text);
  return text ? { text, created_at: finding.created_at } : null;
}

function visibleMilestones(items: TicketMilestone[] | undefined): TicketMilestone[] {
  if (!Array.isArray(items)) return [];
  return items
    .filter((item) => item && visibleText(item.text))
    .slice()
    .sort((a, b) => visibleText(a.created_at).localeCompare(visibleText(b.created_at)));
}

export function PublicTicketPage() {
  const path = useParams()['*'] ?? '';
  const [id, signature, extra] = path.split('/');
  const valid = Boolean(id && signature && extra === undefined);

  const { data: ticket, error, isFetching } = useQuery({
    queryKey: ['public-ticket', id, signature],
    enabled: valid,
    refetchOnWindowFocus: true,
    queryFn: async ({ signal }): Promise<PublicTicket> => {
      const response = await fetch(
        `/api/v1/public/tickets/${encodeURIComponent(id)}/${encodeURIComponent(signature)}`,
        { signal, credentials: 'omit', referrerPolicy: 'no-referrer' },
      );
      if (!response.ok) {
        throw new Error(response.status === 404 ? '此工单链接无效或工单已不存在。' : '暂时无法加载工单，请稍后刷新页面。');
      }
      return response.json();
    },
  });

  const result = visibleText(ticket?.human_conclusion_md) || visibleText(ticket?.user_advice);
  const phenomenon = visibleText(ticket?.problem_phenomenon);
  const symptom = visibleText(ticket?.symptom_text);
  const finding = findingOf(ticket?.latest_finding);
  const milestones = visibleMilestones(ticket?.milestones).filter(
    (item) => item.kind !== 'finding_published' || (!result && item.text !== finding?.text && !item.superseded),
  );
  const findingWhen = formatWhen(finding?.created_at);

  return (
    <main className="public-ticket">
      <article className="public-ticket__card" aria-labelledby="public-ticket-title">
        {valid && ticket && !error ? (
          <>
            <header className="public-ticket__header">
              <div className="public-ticket__number">
                <span>{ticket.number}</span>
                <TicketStatusTag status={ticket.status} resolution={ticket.resolution} />
              </div>
              <h1 id="public-ticket-title">{ticket.title}</h1>
            </header>
            {result || ticket.fixed_version ? (
              <section className="public-ticket__section public-ticket__answer">
                <h2><span className="public-ticket__answer-icon" aria-hidden="true"><MessageOutlined /></span>答复</h2>
                {result && <p>{result}</p>}
                {ticket.fixed_version && <p className="public-ticket__version">修复版本 {ticket.fixed_version}</p>}
              </section>
            ) : null}
            {ticket.pending_questions && ticket.pending_questions.length > 0 && (
              <section className="public-ticket__section public-ticket__questions">
                <h2>请补充以下信息</h2>
                <ul>
                  {ticket.pending_questions.map((question, index) => <li key={index}>{question}</li>)}
                </ul>
              </section>
            )}
            {ticket.latest_reply && (
              <section className="public-ticket__section">
                <h2>最新人工回复</h2>
                <p>{ticket.latest_reply.content}</p>
                <time dateTime={ticket.latest_reply.created_at}>{dateTime.format(new Date(ticket.latest_reply.created_at))}</time>
              </section>
            )}
            {!result && finding ? (
              <section className="public-ticket__section">
                <h2>排查进展</h2>
                <p>{finding.text}</p>
                {findingWhen ? <time dateTime={finding.created_at}>{findingWhen}</time> : null}
              </section>
            ) : null}
            {phenomenon || symptom || ticket.symptom_images?.length ? (
              <section className="public-ticket__section">
                <h2>问题现象</h2>
                {phenomenon && <p>{phenomenon}</p>}
                {phenomenon && symptom && phenomenon !== symptom ? (
                  <details className="public-ticket__original">
                    <summary>查看原始描述与截图</summary>
                    <TicketSymptom text={symptom} images={ticket.symptom_images} />
                  </details>
                ) : <TicketSymptom text={phenomenon ? '' : symptom} images={ticket.symptom_images} />}
              </section>
            ) : null}
            {milestones.length > 0 && (
              <section className="public-ticket__section">
                <h2><ClockCircleOutlined aria-hidden="true" /> 处理记录</h2>
                <ul className="public-ticket__milestones">
                  {milestones.map((item, index) => {
                    const when = formatWhen(item.created_at);
                    return (
                      <li key={visibleText(item.id) || `${index}-${item.created_at ?? ''}`}>
                        <p>{visibleText(item.text)}</p>
                        {when ? <time dateTime={item.created_at}>{when}</time> : null}
                      </li>
                    );
                  })}
                </ul>
              </section>
            )}
            <dl className="public-ticket__details">
              <div><dt>工单来源</dt><dd>{ticketSourceLabel(ticket.source)}</dd></div>
              <div><dt>优先级</dt><dd><PriorityTag priority={ticket.priority} /></dd></div>
              <div><dt>受理时间</dt><dd><time dateTime={ticket.created_at}>{dateTime.format(new Date(ticket.created_at))}</time></dd></div>
              <div><dt>最近更新</dt><dd><time dateTime={ticket.updated_at}>{dateTime.format(new Date(ticket.updated_at))}</time></dd></div>
            </dl>
          </>
        ) : (
          <>
            <h1 id="public-ticket-title">查看工单</h1>
            <p role="status">
              {!valid ? '此工单链接无效。' : isFetching ? '正在加载工单…' : error?.message}
            </p>
          </>
        )}
      </article>
    </main>
  );
}
