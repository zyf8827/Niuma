import { useQuery } from '@tanstack/react-query';
import { Alert, Empty, Segmented, Spin, Typography, theme } from 'antd';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import { api } from '../api/client';
import { cacheHitPercent, formatTokens } from '../format';
import type { ModelUsageReport, ModelUsageRow } from '../types/domain';

const roleLabel: Record<string, string> = {
  dispatcher: '调度 Agent',
  qa: '问答 Agent',
  ticket: '工单 Agent',
  curator: '知识整理',
  memory_reflect: '记忆反思',
  dws_correlation: 'DWS 消息关联 Agent',
  kb_migrator: '知识库迁移',
};

const palette = ['#4f46e5', '#10b981', '#8b5cf6', '#ef4444', '#f59e0b', '#06b6d4', '#ec4899', '#94a3b8'];
const heatColors = ['#e0e7ff', '#a5b4fc', '#6366f1', '#3730a3'];

type HeatMode = 'day' | 'week' | 'sum';
type RangeDays = 7 | 30;

type DayStat = { tokens: number; calls: number; models: Map<string, number> };

function compactNumber(value: number) {
  const abs = Math.abs(value);
  if (abs >= 1e8) return `${trim(value / 1e8)} 亿`;
  if (abs >= 1e4) return `${trim(value / 1e4)} 万`;
  return formatTokens(value);
}

function tooltipTokens(value: number) {
  const abs = Math.abs(value);
  if (abs >= 1e8) return `${trim(value / 1e8)}亿 tokens`;
  if (abs >= 1e4) return `${trim(value / 1e4)}万 tokens`;
  return `${formatTokens(value)} tokens`;
}

function trim(value: number) {
  return value.toFixed(1).replace(/\.0$/, '');
}

function pad(value: number) {
  return String(value).padStart(2, '0');
}

function ymd(y: number, m: number, d: number) {
  return `${y}-${pad(m)}-${pad(d)}`;
}

function shanghaiYMD(date: Date) {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone: 'Asia/Shanghai',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(date);
  const n = (type: string) => Number(parts.find((part) => part.type === type)?.value);
  return { y: n('year'), m: n('month'), d: n('day') };
}

function shanghaiToday(now = new Date()) {
  const { y, m, d } = shanghaiYMD(now);
  return ymd(y, m, d);
}

function addDays(start: string, days: number) {
  const [y, m, d] = start.split('-').map(Number);
  const utc = new Date(Date.UTC(y, m - 1, d + days));
  return ymd(utc.getUTCFullYear(), utc.getUTCMonth() + 1, utc.getUTCDate());
}

function weekdaySun0(date: string) {
  const [y, m, d] = date.split('-').map(Number);
  return new Date(Date.UTC(y, m - 1, d)).getUTCDay();
}

function zhDate(date: string) {
  const [y, m, d] = date.split('-');
  return `${y}年${Number(m)}月${Number(d)}日`;
}

function monthDay(date: string) {
  return `${Number(date.slice(5, 7))}月${Number(date.slice(8, 10))}日`;
}

function rows(items: ModelUsageRow[] | undefined, labelOf: (key: string) => string) {
  return (items ?? []).map((row) => ({
    ...row,
    label: labelOf(row.key),
    total: row.tokens_in + row.tokens_out,
  }));
}

function indexDays(report: ModelUsageReport) {
  const byDay = new Map<string, DayStat>();
  for (const bucket of report.days ?? []) {
    const models = new Map<string, number>();
    for (const model of bucket.models ?? []) models.set(model.key, model.tokens_in + model.tokens_out);
    const tokens = bucket.tokens_in + bucket.tokens_out;
    if (models.size === 0 && tokens > 0) models.set('全部', tokens);
    byDay.set(bucket.start, { tokens, calls: bucket.calls, models });
  }
  return byDay;
}

function heatLevel(value: number, max: number) {
  if (value <= 0 || max <= 0) return '#e8edf5';
  const t = Math.log1p(value) / Math.log1p(max);
  return heatColors[Math.min(heatColors.length - 1, Math.floor(t * heatColors.length))] ?? heatColors[0];
}

function sharePercent(part: number, whole: number) {
  if (whole <= 0) return '0%';
  const pct = (part / whole) * 100;
  return `${pct >= 10 ? pct.toFixed(0) : pct.toFixed(1)}%`;
}

function topSlices(items: { key: string; total: number }[], limit = 6) {
  const ranked = [...items].sort((a, b) => b.total - a.total || a.key.localeCompare(b.key));
  if (ranked.length <= limit) return ranked.filter((item) => item.total > 0);
  const head = ranked.slice(0, limit).filter((item) => item.total > 0);
  const rest = ranked.slice(limit).reduce((sum, item) => sum + item.total, 0);
  if (rest > 0) head.push({ key: '其他', total: rest });
  return head;
}

function monotonePath(xs: number[], ys: number[]) {
  const n = xs.length;
  if (n < 2) return '';
  const delta: number[] = [];
  const slope = new Array<number>(n).fill(0);
  for (let i = 0; i < n - 1; i += 1) delta[i] = (ys[i + 1] - ys[i]) / (xs[i + 1] - xs[i] || 1);
  slope[0] = delta[0];
  slope[n - 1] = delta[n - 2];
  for (let i = 1; i < n - 1; i += 1) {
    slope[i] = delta[i - 1] * delta[i] <= 0 ? 0 : (delta[i - 1] + delta[i]) / 2;
  }
  for (let i = 0; i < n - 1; i += 1) {
    if (Math.abs(delta[i]) < 1e-9) {
      slope[i] = 0;
      slope[i + 1] = 0;
      continue;
    }
    const a = slope[i] / delta[i];
    const b = slope[i + 1] / delta[i];
    const hypot = a * a + b * b;
    if (hypot > 9) {
      const scale = 3 / Math.sqrt(hypot);
      slope[i] = scale * a * delta[i];
      slope[i + 1] = scale * b * delta[i];
    }
  }
  let path = `M ${xs[0]} ${ys[0]}`;
  for (let i = 0; i < n - 1; i += 1) {
    const dx = (xs[i + 1] - xs[i]) / 3;
    path += ` C ${xs[i] + dx} ${ys[i] + slope[i] * dx}, ${xs[i + 1] - dx} ${ys[i + 1] - slope[i + 1] * dx}, ${xs[i + 1]} ${ys[i + 1]}`;
  }
  return path;
}

// useElementWidth tracks the width of an element, for charts that must not
// scale with their container and grids that pick a column count from it.
// The width is null until the element has been measured.
function useElementWidth<T extends HTMLElement>() {
  const ref = useRef<T>(null);
  const [width, setWidth] = useState<number | null>(null);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const update = () => setWidth(el.clientWidth);
    update();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(update);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  return [ref, width] as const;
}

export function ModelUsagePanel({
  ticketId,
  showRoles,
  periods,
  footnote,
}: {
  ticketId?: string;
  showRoles?: boolean;
  periods?: boolean;
  footnote?: string;
}) {
  const query = useQuery({
    queryKey: ticketId ? ['ticket-model-usage', ticketId] : ['model-usage'],
    queryFn: () => (ticketId ? api.ticketModelUsage(ticketId) : api.modelUsage()),
    enabled: ticketId !== '',
  });

  if (query.isLoading) {
    return (
      <div style={{ display: 'grid', placeItems: 'center', minHeight: 120 }}>
        <Spin />
      </div>
    );
  }
  if (query.isError || !query.data) {
    return <Alert type="error" showIcon message={query.error instanceof Error ? query.error.message : '无法读取模型用量'} />;
  }
  return <ModelUsageBody report={query.data} showRoles={showRoles} periods={periods} footnote={footnote} />;
}

export function ModelUsageBody({
  report,
  showRoles,
  periods,
  footnote,
}: {
  report: ModelUsageReport;
  showRoles?: boolean;
  periods?: boolean;
  footnote?: string;
}) {
  if (periods) return <UsageDashboard report={report} showRoles={showRoles} footnote={footnote} />;
  return <UsageBreakdown report={report} showRoles={showRoles} footnote={footnote} />;
}

// The ticket card sits in a sidebar that is only 300–470px wide on desktop
// screens. It is laid out by its own width: no viewport breakpoints and no
// fixed column widths, which overflow or collapse in there.
function UsageBreakdown({ report, showRoles, footnote }: { report: ModelUsageReport; showRoles?: boolean; footnote?: string }) {
  const { token } = theme.useToken();
  const empty = report.totals.calls === 0 && report.totals.tokens_in === 0 && report.totals.tokens_out === 0;
  const cachedTotal = report.totals.cached_tokens_in ?? 0;
  const cachedRate = cacheHitPercent(cachedTotal, report.totals.tokens_in);
  const stats = [
    { title: '调用次数', value: formatTokens(report.totals.calls), note: '' },
    { title: '输入 Token', value: formatTokens(report.totals.tokens_in), note: '' },
    { title: '输入缓存命中', value: cachedRate ?? '0%', note: cachedTotal > 0 ? `命中 ${formatTokens(cachedTotal)}` : '' },
    { title: '输出 Token', value: formatTokens(report.totals.tokens_out), note: '' },
    { title: '合计 Token', value: formatTokens(report.totals.tokens_in + report.totals.tokens_out), note: '' },
  ];
  return (
    <div>
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(112px, 1fr))', gap: '14px 16px' }}>
        {stats.map((stat) => (
          <div key={stat.title} style={{ minWidth: 0 }}>
            <div style={{ fontSize: 14, color: token.colorTextDescription, whiteSpace: 'nowrap' }}>{stat.title}</div>
            <div
              style={{
                marginTop: 4,
                fontSize: 22,
                lineHeight: 1.3,
                color: token.colorTextHeading,
                fontVariantNumeric: 'tabular-nums',
                whiteSpace: 'nowrap',
              }}
            >
              {stat.value}
            </div>
            {stat.note ? (
              <div style={{ marginTop: 2, fontSize: 12, color: token.colorTextTertiary, whiteSpace: 'nowrap' }}>
                {stat.note}
              </div>
            ) : null}
          </div>
        ))}
      </div>
      {empty ? (
        <Empty style={{ marginTop: 24 }} description="还没有模型调用" />
      ) : (
        <>
          <UsageList title="按模型" items={report.models} labelOf={(key) => key} />
          {showRoles ? <UsageList title="按 Agent" items={report.roles} labelOf={(key) => roleLabel[key] ?? key} /> : null}
        </>
      )}
      {footnote ? (
        <Typography.Paragraph type="secondary" style={{ marginTop: 12, marginBottom: 0 }}>
          {footnote}
        </Typography.Paragraph>
      ) : null}
    </div>
  );
}

// UsageList shows one model or agent per row. The same figures need a table
// about 600px wide; rows wrap instead, so nothing is cut off in the sidebar.
function UsageList({ title, items, labelOf }: { title: string; items: ModelUsageRow[] | undefined; labelOf: (key: string) => string }) {
  const { token } = theme.useToken();
  const list = rows(items, labelOf);
  return (
    <>
      <Typography.Text strong style={{ display: 'block', margin: '16px 0 2px' }}>
        {title}
      </Typography.Text>
      {list.map((row, index) => {
        const hit = cacheHitPercent(row.cached_tokens_in, row.tokens_in);
        return (
          <div
            key={row.key}
            style={{ padding: '8px 0', borderBottom: index < list.length - 1 ? `1px solid ${token.colorBorderSecondary}` : undefined }}
          >
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', gap: 12 }}>
              <Typography.Text strong ellipsis style={{ flex: '1 1 0%', minWidth: 0, display: 'block' }}>
                {row.label}
              </Typography.Text>
              <Typography.Text type="secondary" style={{ flex: '0 0 auto', fontVariantNumeric: 'tabular-nums' }}>
                {formatTokens(row.calls)} 次
              </Typography.Text>
            </div>
            <div
              style={{
                display: 'flex',
                flexWrap: 'wrap',
                gap: '2px 12px',
                marginTop: 2,
                fontSize: 12,
                color: token.colorTextSecondary,
                fontVariantNumeric: 'tabular-nums',
              }}
            >
              <span>
                输入 {formatTokens(row.tokens_in)}
                {hit ? `（缓存 ${hit}）` : ''}
              </span>
              <span>输出 {formatTokens(row.tokens_out)}</span>
              <span>合计 {formatTokens(row.total)}</span>
            </div>
          </div>
        );
      })}
    </>
  );
}

function UsageDashboard({ report, showRoles, footnote }: { report: ModelUsageReport; showRoles?: boolean; footnote?: string }) {
  const { token } = theme.useToken();
  const [heat, setHeat] = useState<HeatMode>('day');
  const [range, setRange] = useState<RangeDays>(7);
  const [stripRef, stripWidth] = useElementWidth<HTMLDivElement>();
  const byDay = indexDays(report);
  const today = shanghaiToday();
  const totalTokens = report.totals.tokens_in + report.totals.tokens_out;
  const cachedTotal = report.totals.cached_tokens_in ?? 0;
  const cachedRate = cacheHitPercent(cachedTotal, report.totals.tokens_in);
  let peak = 0;
  for (const stat of byDay.values()) {
    if (stat.tokens > peak) peak = stat.tokens;
  }
  const stats = [
    { label: '累计 Token 数', value: compactNumber(totalTokens), sub: `输入 ${compactNumber(report.totals.tokens_in)} / 输出 ${compactNumber(report.totals.tokens_out)}` },
    {
      label: '输入缓存命中率',
      value: cachedRate ?? (report.totals.tokens_in > 0 ? '0%' : '—'),
      sub: cachedTotal > 0 ? `命中 ${compactNumber(cachedTotal)} / 输入 ${compactNumber(report.totals.tokens_in)}` : '暂无缓存命中记录',
    },
    { label: '峰值日 Token', value: compactNumber(peak), sub: '' },
    { label: '调用次数', value: formatTokens(report.totals.calls), sub: '' },
  ];
  // Four figures across when they fit, two across otherwise. A divider only
  // separates neighbours that share a row.
  const stripCols = (stripWidth ?? 1200) >= 600 ? 4 : 2;
  const divider = `1px solid ${token.colorBorderSecondary}`;
  const panelStyle = {
    marginTop: 16,
    padding: 16,
    borderRadius: 12,
    background: token.colorFillQuaternary,
    border: `1px solid ${token.colorBorderSecondary}`,
  };
  return (
    <div>
      <div
        ref={stripRef}
        style={{
          ...panelStyle,
          marginTop: 0,
          display: 'grid',
          gridTemplateColumns: `repeat(${stripCols}, minmax(0, 1fr))`,
          padding: 0,
        }}
      >
        {stats.map((item, index) => (
          <div
            key={item.label}
            style={{
              textAlign: 'center',
              padding: '16px 8px',
              borderLeft: index % stripCols ? divider : undefined,
              borderTop: index >= stripCols ? divider : undefined,
            }}
          >
            <div style={{ fontSize: 22, fontWeight: 600, letterSpacing: '-0.03em' }}>{item.value}</div>
            <div style={{ marginTop: 4, fontSize: 12, color: token.colorTextSecondary }}>{item.label}</div>
            {item.sub ? <div style={{ marginTop: 2, fontSize: 11, color: token.colorTextTertiary }}>{item.sub}</div> : null}
          </div>
        ))}
      </div>

      <section style={panelStyle}>
        <PanelHead title="Token 活动">
          <Segmented
            size="small"
            value={heat}
            onChange={(value) => setHeat(value as HeatMode)}
            options={[
              { label: '每日', value: 'day' },
              { label: '每周', value: 'week' },
              { label: '累计', value: 'sum' },
            ]}
          />
        </PanelHead>
        <Heatmap byDay={byDay} today={today} mode={heat} />
      </section>

      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginTop: 16 }}>
        <Typography.Text type="secondary">时间范围</Typography.Text>
        <Segmented
          size="small"
          value={range}
          onChange={(value) => setRange(value as RangeDays)}
          options={[
            { label: '近7日', value: 7 },
            { label: '近30日', value: 30 },
          ]}
        />
      </div>

      <section style={panelStyle}>
        <Typography.Text strong>每日 Token 趋势图</Typography.Text>
        <TrendChart byDay={byDay} today={today} range={range} />
      </section>

      <section style={panelStyle}>
        <Typography.Text strong>模型用量</Typography.Text>
        <ModelShare report={report} showRoles={showRoles} />
      </section>

      {footnote ? (
        <Typography.Paragraph type="secondary" style={{ marginTop: 12, marginBottom: 0 }}>
          {footnote}
        </Typography.Paragraph>
      ) : null}
    </div>
  );
}

function PanelHead({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div style={{ display: 'flex', flexWrap: 'wrap', justifyContent: 'space-between', alignItems: 'center', gap: '8px 12px', marginBottom: 12 }}>
      <Typography.Text strong>{title}</Typography.Text>
      {children}
    </div>
  );
}

// HeatDay is one cell of the activity grid; title and detail are its tip.
type HeatDay = { date: string; future: boolean; value: number; title: string; detail: string };
type HeatColumn = { sunday: string; month: string; days: HeatDay[] };

const heatWeeks = 53;
const heatGap = 3;
// Below about 740px the cells would be too small to hit, so the grid keeps
// this width and scrolls instead of shrinking any further.
const heatMinWidth = heatWeeks * 10 + (heatWeeks - 1) * heatGap;
const heatGridStyle = {
  minWidth: heatMinWidth,
  width: '100%',
  display: 'grid',
  gridTemplateColumns: `repeat(${heatWeeks}, minmax(0, 1fr))`,
  gap: heatGap,
};

// heatWeekColumns lays out the last 53 Sunday-to-Saturday weeks up to today.
function heatWeekColumns(byDay: Map<string, DayStat>, today: string, mode: HeatMode): HeatColumn[] {
  const start = addDays(today, -weekdaySun0(today) - 52 * 7);
  let cumTokens = 0;
  let cumCalls = 0;
  return Array.from({ length: heatWeeks }, (_, week) => {
    const sunday = addDays(start, week * 7);
    const saturday = addDays(sunday, 6);
    const weekDate = saturday > today ? today : saturday;
    const days = Array.from({ length: 7 }, (_, offset) => {
      const date = addDays(sunday, offset);
      const future = date > today;
      const dayTokens = future ? 0 : byDay.get(date)?.tokens ?? 0;
      const dayCalls = future ? 0 : byDay.get(date)?.calls ?? 0;
      cumTokens += dayTokens;
      cumCalls += dayCalls;
      return { date, future, dayTokens, dayCalls, cumTokens, cumCalls };
    });
    const weekTokens = days.reduce((sum, day) => sum + day.dayTokens, 0);
    const weekCalls = days.reduce((sum, day) => sum + day.dayCalls, 0);
    // The week and running-total views paint only days that had calls, so the
    // shape of the activity stays visible, and every tip matches its colour.
    const cells = days.map((day): HeatDay => {
      if (mode === 'week') {
        return {
          date: day.date,
          future: day.future,
          value: day.dayTokens > 0 ? weekTokens : 0,
          title: `${zhDate(weekDate)} 当周`,
          detail: `${tooltipTokens(weekTokens)} · ${weekCalls} 次调用`,
        };
      }
      if (mode === 'sum') {
        return {
          date: day.date,
          future: day.future,
          value: day.dayTokens > 0 ? day.cumTokens : 0,
          title: `截至 ${zhDate(day.date)} 累计`,
          detail: `${tooltipTokens(day.cumTokens)} · ${day.cumCalls} 次调用`,
        };
      }
      return {
        date: day.date,
        future: day.future,
        value: day.dayTokens,
        title: zhDate(day.date),
        detail: `${tooltipTokens(day.dayTokens)} · ${day.dayCalls} 次调用`,
      };
    });
    const firstOfMonth = days.find((day) => day.date.endsWith('-01') && !day.future);
    return { sunday, month: firstOfMonth ? `${Number(firstOfMonth.date.slice(5, 7))}月` : '', days: cells };
  });
}

function Heatmap({ byDay, today, mode }: { byDay: Map<string, DayStat>; today: string; mode: HeatMode }) {
  const [tip, setTip] = useState<{ x: number; y: number; title: string; detail: string } | null>(null);
  const scroller = useRef<HTMLDivElement>(null);
  // When the grid scrolls, open on the most recent week rather than on empty history.
  useEffect(() => {
    const el = scroller.current;
    if (el) el.scrollLeft = el.scrollWidth;
  }, []);

  const columns = heatWeekColumns(byDay, today, mode);
  const nextMonth = columns.findIndex((column) => column.month);
  if (columns[0] && (nextMonth < 0 || nextMonth >= 3)) {
    columns[0].month = `${Number(columns[0].sunday.slice(5, 7))}月`;
  }
  let max = 0;
  for (const column of columns) {
    for (const day of column.days) if (day.value > max) max = day.value;
  }
  return (
    <div ref={scroller} style={{ position: 'relative', overflowX: 'auto', paddingBottom: 4 }} onMouseLeave={() => setTip(null)}>
      <div style={{ ...heatGridStyle, height: 16, overflow: 'hidden' }}>
        {columns.map((column) => (
          <div key={column.sunday} style={{ position: 'relative' }}>
            {column.month ? (
              <span style={{ position: 'absolute', left: 0, top: 0, fontSize: 11, color: '#64748b', whiteSpace: 'nowrap' }}>{column.month}</span>
            ) : null}
          </div>
        ))}
      </div>
      <div style={heatGridStyle}>
        {columns.map((column) => (
          <div key={column.sunday} style={{ display: 'flex', flexDirection: 'column', gap: heatGap }}>
            {column.days.map((day) => (
              <div
                key={day.date}
                data-date={day.date}
                onMouseEnter={(event) => {
                  if (day.future) return;
                  const cell = event.currentTarget.getBoundingClientRect();
                  const raw = cell.left + cell.width / 2;
                  setTip({
                    x: Math.min(window.innerWidth - 140, Math.max(140, raw)),
                    y: cell.top,
                    title: day.title,
                    detail: day.detail,
                  });
                }}
                style={{
                  width: '100%',
                  aspectRatio: '1',
                  borderRadius: 3,
                  background: day.future ? '#e8edf5' : heatLevel(day.value, max),
                }}
              />
            ))}
          </div>
        ))}
      </div>
      {tip ? (
        <div
          style={{
            position: 'fixed',
            left: tip.x,
            top: tip.y - 8,
            transform: 'translate(-50%, -100%)',
            background: '#1f2430',
            color: '#fff',
            borderRadius: 8,
            padding: '8px 10px',
            pointerEvents: 'none',
            whiteSpace: 'nowrap',
            zIndex: 2,
            boxShadow: '0 8px 20px rgba(15, 23, 42, 0.18)',
          }}
        >
          <div style={{ fontSize: 13 }}>{tip.title}</div>
          <div style={{ marginTop: 2, fontSize: 12, color: '#cbd5e1' }}>{tip.detail}</div>
        </div>
      ) : null}
    </div>
  );
}

function TrendChart({ byDay, today, range }: { byDay: Map<string, DayStat>; today: string; range: RangeDays }) {
  const { token } = theme.useToken();
  const [hover, setHover] = useState<number | null>(null);
  const [boxRef, boxWidth] = useElementWidth<HTMLDivElement>();
  const dates = Array.from({ length: range }, (_, index) => addDays(today, index - (range - 1)));
  const totals = new Map<string, number>();
  for (const date of dates) {
    for (const [model, tokens] of byDay.get(date)?.models ?? []) totals.set(model, (totals.get(model) ?? 0) + tokens);
  }
  const slices = topSlices([...totals.entries()].map(([key, total]) => ({ key, total })));
  const named = new Set(slices.filter((slice) => slice.key !== '其他').map((slice) => slice.key));
  const series = slices.map((slice, index) => ({
    key: slice.key,
    color: palette[index % palette.length],
    values: dates.map((date) => {
      const models = byDay.get(date)?.models;
      if (!models) return 0;
      if (slice.key !== '其他') return models.get(slice.key) ?? 0;
      let rest = 0;
      for (const [model, tokens] of models) if (!named.has(model)) rest += tokens;
      return rest;
    }),
  }));
  const max = Math.max(1, ...series.flatMap((item) => item.values));
  // One viewBox unit is one CSS pixel at any panel width, so labels and lines
  // keep their size instead of scaling with the chart.
  const width = Math.max(280, boxWidth ?? 720);
  const height = Math.max(180, Math.min(240, Math.round(width * 0.28)));
  const left = 52;
  const right = 12;
  const top = 16;
  const bottom = 28;
  const plotW = width - left - right;
  const plotH = height - top - bottom;
  const xAt = (index: number) => left + (dates.length === 1 ? plotW / 2 : (plotW * index) / (dates.length - 1));
  const yAt = (value: number) => top + plotH - (plotH * value) / max;
  const hasData = series.some((item) => item.values.some((value) => value > 0));
  // A date label is about 52px wide. Show every few dates so labels never
  // collide, and always the latest one, which would otherwise fall off the edge.
  const labelStep = Math.max(range === 7 ? 1 : 3, Math.ceil((dates.length * 52) / plotW));
  const last = dates.length - 1;
  const showLabel = (index: number) => index === last || (index % labelStep === 0 && last - index >= labelStep);
  const anchor = (index: number) => (index === 0 ? 'start' : index === last ? 'end' : 'middle');
  return (
    <div ref={boxRef}>
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: '6px 14px', margin: '10px 0' }}>
        {series.map((item) => (
          <span key={item.key} style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12, color: token.colorTextSecondary }}>
            <span style={{ width: 8, height: 8, borderRadius: 99, background: item.color }} />
            {item.key}
          </span>
        ))}
      </div>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        width="100%"
        role="img"
        aria-label="每日 Token 趋势"
        style={{ display: 'block', fontFamily: 'inherit' }}
        onMouseLeave={() => setHover(null)}
        onMouseMove={(event) => {
          const rect = event.currentTarget.getBoundingClientRect();
          const x = ((event.clientX - rect.left) / rect.width) * width;
          let nearest = 0;
          let best = Number.POSITIVE_INFINITY;
          dates.forEach((_, index) => {
            const dist = Math.abs(xAt(index) - x);
            if (dist < best) {
              best = dist;
              nearest = index;
            }
          });
          setHover(nearest);
        }}
      >
        {[0, 0.5, 1].map((tick) => {
          const y = yAt(max * tick);
          return (
            <g key={tick}>
              <line x1={left} x2={width - right} y1={y} y2={y} stroke={token.colorBorderSecondary} strokeDasharray="3 4" />
              <text x={left - 8} y={y + 4} textAnchor="end" fontSize="11" fill={token.colorTextSecondary}>
                {compactNumber(max * tick)}
              </text>
            </g>
          );
        })}
        {dates.map((date, index) =>
          showLabel(index) ? (
            <text key={date} x={xAt(index)} y={height - 8} textAnchor={anchor(index)} fontSize="11" fill={token.colorTextSecondary}>
              {monthDay(date)}
            </text>
          ) : null,
        )}
        {hasData
          ? series.map((item) => {
              const xs = item.values.map((_, index) => xAt(index));
              const ys = item.values.map((value) => yAt(value));
              return <path key={item.key} d={monotonePath(xs, ys)} fill="none" stroke={item.color} strokeWidth="2" />;
            })
          : null}
        {hover != null ? (
          <g>
            <line x1={xAt(hover)} x2={xAt(hover)} y1={top} y2={top + plotH} stroke={token.colorTextQuaternary} />
            {series.map((item) => (
              <circle key={item.key} cx={xAt(hover)} cy={yAt(item.values[hover] ?? 0)} r="3.5" fill={item.color} />
            ))}
          </g>
        ) : null}
      </svg>
      {!hasData ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="这个范围里还没有调用" /> : null}
      {hover != null && hasData ? (
        <div style={{ marginTop: 4, fontSize: 12, color: token.colorTextSecondary }}>
          {zhDate(dates[hover])}
          {series.map((item) => (
            <span key={item.key} style={{ marginLeft: 12 }}>
              <span style={{ color: item.color }}>● </span>
              {item.key} {tooltipTokens(item.values[hover] ?? 0)}
            </span>
          ))}
        </div>
      ) : null}
    </div>
  );
}

function ModelShare({ report, showRoles }: { report: ModelUsageReport; showRoles?: boolean }) {
  const { token } = theme.useToken();
  const modelRows = rows(report.models, (key) => key);
  const modelByKey = new Map(modelRows.map((row) => [row.label, row]));
  const slices = topSlices(modelRows.map((row) => ({ key: row.label, total: row.total })));
  const whole = slices.reduce((sum, slice) => sum + slice.total, 0);
  const radius = 52;
  const circumference = 2 * Math.PI * radius;
  let offset = 0;
  const gap = slices.length > 1 ? 2 : 0;
  const roleRows = rows(report.roles, (key) => roleLabel[key] ?? key);
  const roleMax = Math.max(1, ...roleRows.map((row) => row.total));
  return (
    // The ring and its legend form one centred group. The legend stops growing
    // on wide panels, and drops below the ring on narrow ones.
    <div style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', justifyContent: 'center', gap: '20px 48px', marginTop: 12 }}>
      <svg viewBox="0 0 160 160" style={{ flex: '0 1 200px', maxWidth: 200, display: 'block' }} role="img" aria-label="模型占比">
        <circle cx="80" cy="80" r={radius} fill="none" stroke={token.colorFillSecondary} strokeWidth="16" />
        <g transform="rotate(-90 80 80)">
          {whole > 0
            ? slices.map((slice, index) => {
                const length = Math.max(0, (slice.total / whole) * circumference - gap);
                const dash = `${length} ${circumference - length}`;
                const circle = (
                  <circle
                    key={slice.key}
                    cx="80"
                    cy="80"
                    r={radius}
                    fill="none"
                    stroke={palette[index % palette.length]}
                    strokeWidth="16"
                    strokeDasharray={dash}
                    strokeDashoffset={-offset}
                  />
                );
                offset += length + gap;
                return circle;
              })
            : null}
        </g>
        <text x="80" y="84" textAnchor="middle" fontSize="16" fontWeight="600" fill={token.colorText}>
          {compactNumber(whole)}
        </text>
      </svg>
      <div style={{ flex: '1 1 320px', maxWidth: 560, minWidth: 0 }}>
        {slices.length === 0 ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="还没有模型调用" /> : null}
        {slices.map((slice, index) => {
          const row = modelByKey.get(slice.key);
          const hitPct = row ? cacheHitPercent(row.cached_tokens_in, row.tokens_in) : null;
          return (
            <div key={slice.key} style={{ display: 'flex', alignItems: 'center', gap: 10, padding: '8px 0', borderBottom: `1px solid ${token.colorBorderSecondary}` }}>
              <span style={{ width: 8, height: 8, borderRadius: 99, background: palette[index % palette.length], flex: '0 0 auto' }} />
              <div style={{ flex: 1, minWidth: 0 }}>
                <div style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{slice.key}</div>
                <div style={{ fontSize: 12, color: token.colorTextSecondary }}>
                  {tooltipTokens(slice.total)}
                  {hitPct ? ` · 缓存 ${hitPct}` : ''}
                </div>
              </div>
              <div style={{ color: token.colorTextSecondary }}>{sharePercent(slice.total, whole)}</div>
            </div>
          );
        })}
        {showRoles && roleRows.length > 0 ? (
          <div style={{ marginTop: 16 }}>
            <Typography.Text type="secondary">按 Agent</Typography.Text>
            {roleRows.map((row) => {
              const hitPct = cacheHitPercent(row.cached_tokens_in, row.tokens_in);
              return (
                <div key={row.key} style={{ display: 'grid', gridTemplateColumns: '88px 1fr auto', gap: 8, alignItems: 'center', marginTop: 8 }}>
                  <span style={{ fontSize: 13 }}>{row.label}</span>
                  <span style={{ height: 6, borderRadius: 99, background: token.colorFillSecondary }}>
                    <span style={{ display: 'block', height: 6, borderRadius: 99, width: `${(row.total / roleMax) * 100}%`, background: token.colorPrimary }} />
                  </span>
                  <span style={{ fontSize: 12, color: token.colorTextSecondary, whiteSpace: 'nowrap' }}>
                    {compactNumber(row.total)}
                    {hitPct ? ` · 缓存 ${hitPct}` : ''}
                  </span>
                </div>
              );
            })}
          </div>
        ) : null}
      </div>
    </div>
  );
}
