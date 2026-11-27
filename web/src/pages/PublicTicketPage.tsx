import { useQuery } from '@tanstack/react-query';
import { useParams } from 'react-router-dom';
import { PriorityTag, TicketStatusTag } from '../components/TicketBadges';
import type { PublicTicket } from '../types/domain';
import './public-ticket.css';

const dateTime = new Intl.DateTimeFormat('zh-CN', {
  dateStyle: 'medium',
  timeStyle: 'short',
});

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

  const result = ticket?.human_conclusion_md || ticket?.user_advice;

  return (
    <main className="public-ticket">
      <article className="public-ticket__card" aria-labelledby="public-ticket-title">
        {valid && ticket && !error ? (
          <>
            <p className="public-ticket__number">{ticket.number}</p>
            <h1 id="public-ticket-title">{ticket.title}</h1>
            {result || ticket.fixed_version ? (
              <section className="public-ticket__section">
                <h2>处理结果</h2>
                {result && <p>{result}</p>}
                {ticket.fixed_version && <p>修复版本：{ticket.fixed_version}</p>}
              </section>
            ) : null}
            {ticket.pending_questions && ticket.pending_questions.length > 0 && (
              <section className="public-ticket__section">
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
            <dl className="public-ticket__details">
              <div><dt>当前状态</dt><dd><TicketStatusTag status={ticket.status} /></dd></div>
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
