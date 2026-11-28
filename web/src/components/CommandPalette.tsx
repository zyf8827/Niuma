import { SearchOutlined } from '@ant-design/icons';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { Empty, Input, Modal, Tag, Typography, type InputRef } from 'antd';
import { useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import type { User } from '../types/domain';
import { TicketStatusTag } from './TicketBadges';
import { NAV_DESTINATIONS } from '../layouts/navigation';
import { projectSectionPath } from '../layouts/projectSections';

// ⌘ K on a Mac, Ctrl K everywhere else.
export const SEARCH_SHORTCUT = /Mac|iPhone|iPad|iPod/i.test(navigator.userAgent) ? '⌘ K' : 'Ctrl K';

export function isSearchShortcut(event: KeyboardEvent) {
  return (event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key.toLowerCase() === 'k';
}

interface PaletteItem {
  key: string;
  group: string;
  label: ReactNode;
  hint?: ReactNode;
  onSelect: () => void;
}

function includes(text: string, query: string) {
  return text.toLowerCase().includes(query);
}

// The command palette jumps to a page or a project, or opens a ticket by number or title.
export function CommandPalette({ open, onClose, user }: { open: boolean; onClose: () => void; user: User }) {
  const navigate = useNavigate();
  const [query, setQuery] = useState('');
  const [debounced, setDebounced] = useState('');
  const [activeIndex, setActiveIndex] = useState(0);
  const listRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<InputRef>(null);

  const { data: projectsData } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects, enabled: open });
  const { data: ticketData, isFetching: ticketsFetching } = useQuery({
    queryKey: ['ticket-search', debounced],
    queryFn: () => api.listTickets({ q: debounced }),
    enabled: open && debounced.length > 0,
    placeholderData: keepPreviousData,
    gcTime: 60_000,
  });

  useEffect(() => {
    const timer = window.setTimeout(() => setDebounced(query.trim()), 250);
    return () => window.clearTimeout(timer);
  }, [query]);

  // Reopening starts from a clean state.
  useEffect(() => {
    if (open) setQuery('');
  }, [open]);

  // New results move the highlight back to the top.
  useEffect(() => {
    setActiveIndex(0);
  }, [debounced, open]);

  // The modal mounts its content before showing it, so React's own autoFocus lands on a hidden
  // input and focus ends up on the dialog container. Focus it once it is on screen.
  useEffect(() => {
    if (!open) return;
    const focusInput = () => inputRef.current?.focus({ cursor: 'all' });
    focusInput();
    const timer = window.setTimeout(focusInput, 0);
    return () => window.clearTimeout(timer);
  }, [open]);

  const isAdmin = user.role === 'super_admin';
  const projects = projectsData?.items;
  const projectKey = useMemo(() => new Map((projects ?? []).map((p) => [p.id, p.key])), [projects]);

  const items = useMemo<PaletteItem[]>(() => {
    const result: PaletteItem[] = [];
    NAV_DESTINATIONS.filter((page) => isAdmin || !page.adminOnly).forEach((page) => {
      if (debounced && !includes(`${page.label} ${page.keywords}`, debounced)) return;
      result.push({
        key: `page:${page.to}`,
        group: '页面',
        label: page.label,
        onSelect: () => navigate(page.to),
      });
    });
    (projects ?? [])
      .filter((p) => !debounced || [p.key, p.name, p.description ?? ''].some((field) => includes(field, debounced)))
      .slice(0, 6)
      .forEach((p) => {
        result.push({
          key: `project:${p.id}`,
          group: '项目',
          label: p.name,
          hint: <Tag style={{ marginInlineEnd: 0 }}>{p.key}</Tag>,
          onSelect: () => navigate(projectSectionPath(p.id, 'tickets')),
        });
      });
    (ticketData?.items ?? []).slice(0, 8).forEach((t) => {
      result.push({
        key: `ticket:${t.id}`,
        group: '工单',
        label: (
          <span className="mendora-palette-ticket">
            <span className="mendora-palette-number">{t.number}</span>
            <Typography.Text ellipsis style={{ flex: '1 1 0%', minWidth: 0 }}>
              {t.title}
            </Typography.Text>
          </span>
        ),
        hint: (
          <span className="mendora-palette-hint">
            {projectKey.get(t.project_id) && <Tag style={{ marginInlineEnd: 0 }}>{projectKey.get(t.project_id)}</Tag>}
            <TicketStatusTag status={t.status} />
          </span>
        ),
        onSelect: () => navigate(`/tickets/${t.id}`),
      });
    });
    return result;
  }, [isAdmin, debounced, navigate, projectKey, projects, ticketData]);

  const active = Math.min(activeIndex, Math.max(items.length - 1, 0));

  useEffect(() => {
    listRef.current?.querySelector('[data-active="true"]')?.scrollIntoView({ block: 'nearest' });
  }, [active]);

  const choose = (item: PaletteItem | undefined) => {
    if (!item) return;
    onClose();
    item.onSelect();
  };

  // Arrow and Enter keys are handled on the window so they work while focus is still moving
  // into the input, and never scroll the page behind the palette.
  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'ArrowDown') {
        event.preventDefault();
        setActiveIndex((index) => Math.min(index + 1, items.length - 1));
      } else if (event.key === 'ArrowUp') {
        event.preventDefault();
        setActiveIndex((index) => Math.max(index - 1, 0));
      } else if (event.key === 'Enter' && !event.isComposing) {
        // Enter also confirms an IME composition; that one must not open a result.
        event.preventDefault();
        choose(items[active]);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [open, items, active]);

  let lastGroup = '';

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      closable={false}
      centered
      width={640}
      afterOpenChange={(shown) => {
        if (shown) inputRef.current?.focus({ cursor: 'all' });
      }}
      className="mendora-palette"
      styles={{ content: { padding: 0 }, body: { padding: 0 } }}
      destroyOnHidden
    >
      <div className="mendora-palette-input">
        <SearchOutlined />
        <Input
          ref={inputRef}
          size="large"
          variant="borderless"
          autoFocus
          value={query}
          aria-label="搜索工单、项目或页面"
          placeholder="搜索工单、项目，或跳转页面…"
          onChange={(event) => setQuery(event.target.value)}
        />
      </div>

      <div className="mendora-palette-results" ref={listRef} role="listbox" aria-label="搜索结果">
        {items.length === 0 && (
          <div className="mendora-palette-empty">
            {ticketsFetching && !ticketData ? (
              '正在搜索工单…'
            ) : (
              <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="没有匹配的结果" />
            )}
          </div>
        )}
        {items.map((item, index) => {
          const showGroup = item.group !== lastGroup;
          lastGroup = item.group;
          return (
            <div key={item.key}>
              {showGroup && <div className="mendora-palette-group">{item.group}</div>}
              <div
                role="option"
                aria-selected={index === active}
                data-active={index === active}
                className={`mendora-palette-item${index === active ? ' is-active' : ''}`}
                onMouseEnter={() => setActiveIndex(index)}
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => choose(item)}
              >
                <span className="mendora-palette-label">{item.label}</span>
                {item.hint}
              </div>
            </div>
          );
        })}
      </div>

      <div className="mendora-palette-footer">
        <span>
          <kbd className="mendora-kbd mendora-kbd--bare">↑</kbd>
          <kbd className="mendora-kbd mendora-kbd--bare">↓</kbd>
          选择
        </span>
        <span>
          <kbd className="mendora-kbd mendora-kbd--bare">↵</kbd>
          打开
        </span>
        <span>
          <kbd className="mendora-kbd mendora-kbd--bare">esc</kbd>
          关闭
        </span>
      </div>
    </Modal>
  );
}
