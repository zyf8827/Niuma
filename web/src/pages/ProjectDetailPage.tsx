import {
  CheckCircleOutlined,
  CloseCircleOutlined,
  DownOutlined,
  ExportOutlined,
  MoreOutlined,
  RedoOutlined,
  RobotOutlined,
  SaveOutlined,
  StopOutlined,
  SyncOutlined,
} from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Col,
  ConfigProvider,
  Dropdown,
  Form,
  Input,
  InputNumber,
  Modal,
  Row,
  Select,
  Space,
  Switch,
  Table,
  Tabs,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd';
import type { MenuProps } from 'antd';
import { useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { Link, Navigate, NavLink, useNavigate, useNavigationType, useParams, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { CHAT_SCENARIOS } from '../modelScenarios';
import { CodeEditor } from '../components/CodeEditor';
import { MemoryChangeHistory } from '../components/MemoryChangeHistory';
import { MobileTicketList } from '../components/MobileTicketList';
import { ProjectTicketNotifications } from '../components/ProjectTicketNotifications';
import { ProjectLifecycleSettings } from '../components/ProjectLifecycleSettings';
import { ProjectReposPanel } from '../components/ProjectReposPanel';
import { HandlingModeTag, PriorityTag, TicketSourceTag, TicketStatusTag, priorityLevels } from '../components/TicketBadges';
import { TicketPreviewDrawer, type TicketQuickAction } from '../components/TicketPreviewDrawer';
import { TicketToolbar } from '../components/TicketToolbar';
import { ProjectKBPanel } from '../components/kb/ProjectKBPanel';
import { ProjectIMAccounts } from '../components/ProjectIMAccounts';
import { ProjectRuntimePanel } from '../components/ProjectRuntimePanel';
import {
  blankTechAssistTargetSecrets,
  sanitizeTechAssistTargets,
  TechAssistTargetsField,
  type TechAssistTargetForm,
} from '../components/TechAssistTargetsField';
import {
  PROJECT_SETTINGS_SECTIONS,
  isProjectSection,
  isProjectSettingsSection,
  parseProjectSectionPath,
  projectSectionPath,
  type ProjectSection,
} from '../layouts/projectSections';
import type { AgentRole, ModelKind, ProjectAgentConfig, Ticket } from '../types/domain';
import { COMPACT_LAYOUT_QUERY, useMediaQuery } from '../utils/useMediaQuery';

const ROLE_LABELS: Record<AgentRole, string> = {
  dispatcher: '调度 Agent',
  dws_correlation: 'DWS 消息关联 Agent',
  ticket: '工单 Agent',
  curator: '总结 Agent',
  memory_reflect: '记忆反思',
  kb_migrator: '知识库导入',
};

// Tickets per page in the phone layout, which has no room for the table's pager controls.
const MOBILE_TICKET_PAGE_SIZE = 20;

// Where the phone layout left a project's ticket list. It opens every ticket on its own page, and
// a page that was rerouted comes back too short for the browser to restore its scroll, so the
// list keeps its filters, page and scroll offset until the next visit.
interface TicketListView {
  query: string;
  status: string;
  reporter: string;
  onlyOpen: boolean;
  page: number;
  scrollY: number;
}

const ticketListViewKey = (projectId: string) => `niuma:ticket-list:${projectId}`;

function readTicketListView(projectId: string): TicketListView | null {
  try {
    const stored: unknown = JSON.parse(sessionStorage.getItem(ticketListViewKey(projectId)) ?? 'null');
    if (!stored || typeof stored !== 'object') return null;
    const { query, status, reporter, onlyOpen, page, scrollY } = stored as Partial<TicketListView>;
    if (typeof query !== 'string' || typeof status !== 'string' || typeof reporter !== 'string') return null;
    return {
      query,
      status,
      reporter,
      onlyOpen: onlyOpen !== false,
      page: typeof page === 'number' && page >= 1 ? Math.floor(page) : 1,
      scrollY: typeof scrollY === 'number' && scrollY >= 0 ? scrollY : 0,
    };
  } catch {
    return null;
  }
}

function storeTicketListView(projectId: string, view: TicketListView | null) {
  try {
    if (view) sessionStorage.setItem(ticketListViewKey(projectId), JSON.stringify(view));
    else sessionStorage.removeItem(ticketListViewKey(projectId));
  } catch {
    // Without storage the list starts from its defaults on the way back.
  }
}

function AgentSectionTitle({ title, hint }: { title: string; hint?: string }) {
  return (
    <Col span={24}>
      <Typography.Title level={5} style={{ marginTop: 4, marginBottom: hint ? 0 : 12 }}>
        {title}
      </Typography.Title>
      {hint ? (
        <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
          {hint}
        </Typography.Paragraph>
      ) : null}
    </Col>
  );
}
function canMarkResolved(tk: Ticket): boolean {
  if (tk.can_mark_resolved !== undefined) return tk.can_mark_resolved;
  if (tk.status === 'confirmed_issue') return false;
  if (tk.status === 'closed') {
    return ['', 'manual', 'auto_closed', 'unresolved', 'waiting_info_timeout'].includes(tk.resolution ?? '');
  }
  return true;
}

function ticketHasConclusion(tk: Ticket): boolean {
  if (tk.human_conclusion_md?.trim()) return true;
  const c = tk.ai_conclusion;
  return Boolean(c && (c.evidence?.length ?? 0) > 0 && (c.summary?.trim() || c.user_advice?.trim()));
}

function canReturnToAI(tk: Ticket): boolean {
  return tk.handling_mode === 'human' && (tk.status === 'human_handling' || tk.status === 'escalated');
}

function formatTicketTime(value?: string): string {
  if (!value) return '-';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return '-';
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

export function ProjectDetailPage() {
  const { projectId = '', '*': rest = '' } = useParams();
  const [searchParams] = useSearchParams();
  const navigate = useNavigate();
  const navigationType = useNavigationType();
  const qc = useQueryClient();

  // The URL names the section. A section stays mounted once visited, only hidden,
  // so unsaved edits survive switching the way they did under tabs.
  const section = parseProjectSectionPath(rest);
  const [visitedState, setVisitedState] = useState<{ projectId: string; sections: ProjectSection[] }>({
    projectId,
    sections: [],
  });
  const visited = visitedState.projectId === projectId ? visitedState.sections : section ? [section] : [];

  useEffect(() => {
    if (section && !visited.includes(section)) {
      setVisitedState({ projectId, sections: [...visited, section] });
    }
  }, [projectId, section, visited]);

  useEffect(() => {
    window.scrollTo({ top: 0 });
  }, [section]);

  const { data: me } = useQuery({ queryKey: ['me'], queryFn: api.me });
  const { data: detail, isLoading } = useQuery({
    queryKey: ['project', projectId],
    queryFn: () => api.getProject(projectId),
    enabled: !!projectId,
  });
  const { data: sysCfg } = useQuery({ queryKey: ['system-config'], queryFn: api.getSystemConfig });

  const isSuperAdmin = me?.user.role === 'super_admin';

  // Project tickets
  // In the compact layout the tickets are cards, paged here, and open on their own page.
  const compact = useMediaQuery(COMPACT_LAYOUT_QUERY);
  // Going back to the cards from a ticket brings the list back as it was left. Arriving any
  // other way starts it from the defaults.
  const [leftView] = useState(() => (compact && navigationType === 'POP' ? readTicketListView(projectId) : null));
  const [ticketQuery, setTicketQuery] = useState(leftView?.query ?? '');
  const [ticketStatus, setTicketStatus] = useState<string>(leftView?.status ?? '');
  const [ticketReporter, setTicketReporter] = useState<string>(leftView?.reporter ?? '');
  const [onlyOpen, setOnlyOpen] = useState(leftView?.onlyOpen ?? true);
  const [previewTicketId, setPreviewTicketId] = useState<string | null>(null);
  // The page belongs to one project and one set of filters; another list starts at the first page.
  const ticketListKey = JSON.stringify([projectId, ticketQuery, ticketStatus, ticketReporter, onlyOpen]);
  const [ticketPageState, setTicketPageState] = useState({ list: ticketListKey, page: leftView?.page ?? 1 });
  const ticketPage = ticketPageState.list === ticketListKey ? ticketPageState.page : 1;
  const setTicketPage = (page: number) => setTicketPageState({ list: ticketListKey, page });
  const [selectedRowKeys, setSelectedRowKeys] = useState<string[]>([]);
  const [actionPending, setActionPending] = useState(false);
  const [outcomeModal, setOutcomeModal] = useState<{ mode: 'close' | 'mark_resolved'; tickets: Ticket[] } | null>(null);
  const [outcomeForm] = Form.useForm<{ resolution: string; human_conclusion_md?: string }>();
  const outcomeResolution = Form.useWatch('resolution', outcomeForm) ?? 'resolved';
  const [newTicketOpen, setNewTicketOpen] = useState(false);
  const [newTicketForm] = Form.useForm<{ title: string; summary?: string; priority: string }>();

  const { data: ticketsData, isLoading: ticketsLoading } = useQuery({
    queryKey: ['project-tickets', projectId, ticketStatus, ticketQuery],
    queryFn: () =>
      api.listTickets({
        project_id: projectId,
        status: ticketStatus || undefined,
        q: ticketQuery.trim() || undefined,
      }),
    enabled: !!projectId,
  });

  const reporterOptions = useMemo(() => {
    const names = new Set<string>();
    for (const tk of ticketsData?.items ?? []) {
      const name = tk.reporter_name?.trim();
      if (name) names.add(name);
    }
    if (ticketReporter && !names.has(ticketReporter)) {
      names.add(ticketReporter);
    }
    return Array.from(names)
      .sort((a, b) => a.localeCompare(b, 'zh-CN'))
      .map((name) => ({ value: name, label: name }));
  }, [ticketsData?.items, ticketReporter]);

  const displayedTickets = useMemo(() => {
    return (ticketsData?.items ?? []).filter((tk) => {
      if (onlyOpen && tk.status === 'closed') return false;
      if (ticketReporter && (tk.reporter_name?.trim() || '') !== ticketReporter) return false;
      return true;
    });
  }, [ticketsData?.items, onlyOpen, ticketReporter]);

  const ticketPageCount = Math.max(1, Math.ceil(displayedTickets.length / MOBILE_TICKET_PAGE_SIZE));
  const currentTicketPage = Math.min(ticketPage, ticketPageCount);
  const showPreview = Boolean(previewTicketId) && !compact;

  // What was left is good for one visit.
  useEffect(() => {
    storeTicketListView(projectId, null);
  }, [projectId]);

  const restoreScrollY = leftView?.scrollY ?? 0;
  const scrollRestored = useRef(false);
  // The tickets pane mounts in the render after the page's first, and its cards are what give
  // the page its height back. A frame after that, so later than the section effect above.
  const ticketsPaneShown = visited.includes('tickets');
  useEffect(() => {
    if (scrollRestored.current || restoreScrollY === 0 || !ticketsData || !ticketsPaneShown) return;
    const frame = requestAnimationFrame(() => {
      scrollRestored.current = true;
      window.scrollTo({ top: restoreScrollY });
    });
    return () => cancelAnimationFrame(frame);
  }, [restoreScrollY, ticketsData, ticketsPaneShown]);

  const visibleSelectedTickets = useMemo(() => {
    const selectedSet = new Set(selectedRowKeys);
    return displayedTickets.filter((tk) => selectedSet.has(tk.id));
  }, [displayedTickets, selectedRowKeys]);

  const visibleSelectedKeys = useMemo(
    () => visibleSelectedTickets.map((tk) => tk.id),
    [visibleSelectedTickets],
  );

  const invalidateTicketQueries = (affectedIds: string[]) => {
    qc.invalidateQueries({ queryKey: ['project-tickets', projectId] });
    qc.invalidateQueries({ queryKey: ['tickets'] });
    qc.invalidateQueries({ queryKey: ['agent-runtime'] });
    if (previewTicketId && affectedIds.includes(previewTicketId)) {
      qc.invalidateQueries({ queryKey: ['ticket', previewTicketId] });
      qc.invalidateQueries({ queryKey: ['ticket-timeline', previewTicketId] });
    }
  };

  const runTicketActions = async (
    targets: Ticket[],
    action: 'takeover' | 'return_to_ai' | 'reopen' | 'close' | 'mark_resolved',
    options?: { reason?: string; outcome?: { resolution: string; human_conclusion_md?: string } },
  ) => {
    if (targets.length === 0) return;
    setActionPending(true);
    try {
      const results = await Promise.allSettled(
        targets.map((tk) => api.ticketAction(tk.id, action, options?.reason, options?.outcome)),
      );
      const succeededIds: string[] = [];
      const errors: string[] = [];
      results.forEach((res, idx) => {
        if (res.status === 'fulfilled') {
          succeededIds.push(targets[idx].id);
        } else {
          const msg = res.reason instanceof Error ? res.reason.message : '操作失败';
          errors.push(`${targets[idx].number}：${msg}`);
        }
      });

      if (succeededIds.length > 0) {
        invalidateTicketQueries(succeededIds);
        const doneSet = new Set(succeededIds);
        setSelectedRowKeys((prev) => prev.filter((id) => !doneSet.has(id)));
      }

      const actionLabel: Record<typeof action, string> = {
        takeover: '已转为人工处理',
        return_to_ai: '已交回智能体继续处理',
        reopen: '已重开',
        close: '已关闭',
        mark_resolved: '已标记为已解决',
      };

      if (errors.length === 0) {
        message.success(
          targets.length === 1
            ? `${targets[0].number} ${actionLabel[action]}`
            : `已处理 ${succeededIds.length} 个工单（${actionLabel[action]}）`,
        );
      } else if (succeededIds.length > 0) {
        message.warning(`成功 ${succeededIds.length} 个，失败 ${errors.length} 个：${errors[0]}`);
      } else {
        message.error(errors[0]);
      }
      return errors.length === 0;
    } finally {
      setActionPending(false);
    }
  };

  const openOutcomeModal = (mode: 'close' | 'mark_resolved', targets: Ticket[]) => {
    const eligible =
      mode === 'close'
        ? targets.filter((t) => t.status !== 'closed')
        : targets.filter((t) => canMarkResolved(t));
    if (eligible.length === 0) {
      message.info(mode === 'close' ? '所选工单均已关闭' : '所选工单当前状态不支持标记已解决');
      return;
    }
    outcomeForm.setFieldsValue({
      resolution: 'resolved',
      human_conclusion_md: eligible.length === 1 ? (eligible[0].human_conclusion_md ?? '') : '',
    });
    setOutcomeModal({ mode, tickets: eligible });
  };

  const confirmBatchAction = (action: 'takeover' | 'return_to_ai' | 'reopen', targets: Ticket[]) => {
    const eligible =
      action === 'takeover'
        ? targets.filter((t) => t.status !== 'closed' && t.handling_mode === 'ai')
        : action === 'return_to_ai'
          ? targets.filter((t) => canReturnToAI(t))
          : targets.filter((t) => t.status === 'closed');
    if (eligible.length === 0) {
      const emptyMsg =
        action === 'takeover'
          ? '所选工单中没有可转为人工处理的 AI 工单'
          : action === 'return_to_ai'
            ? '所选工单中没有可交回智能体的工单'
            : '所选工单中没有已关闭的工单';
      message.info(emptyMsg);
      return;
    }
    const reason = action === 'takeover' ? '转为人工处理，停止自动回复' : undefined;
    if (eligible.length === 1) {
      void runTicketActions(eligible, action, { reason });
      return;
    }
    const titles: Record<typeof action, string> = {
      takeover: '批量转为人工处理',
      return_to_ai: '批量交回智能体处理',
      reopen: '批量重开工单',
    };
    Modal.confirm({
      title: titles[action],
      content: `将对 ${eligible.length} 个符合条件的工单执行操作（共选中 ${targets.length} 个），确认继续吗？`,
      okText: '确认执行',
      cancelText: '取消',
      onOk: () => runTicketActions(eligible, action, { reason }),
    });
  };

  const handleQuickAction = (tk: Ticket, action: TicketQuickAction) => {
    if (action === 'close' || action === 'mark_resolved') {
      openOutcomeModal(action, [tk]);
      return;
    }
    const reason = action === 'takeover' ? '转为人工处理，停止自动回复' : undefined;
    void runTicketActions([tk], action, { reason });
  };

  const rowStatusMenuItems = (record: Ticket): MenuProps['items'] => [
    {
      key: 'mark_resolved',
      icon: <CheckCircleOutlined />,
      label: '标记已解决',
      disabled: !canMarkResolved(record),
      onClick: () => openOutcomeModal('mark_resolved', [record]),
    },
    {
      key: 'takeover',
      icon: <StopOutlined />,
      label: '转为人工处理',
      disabled: record.status === 'closed' || record.handling_mode !== 'ai',
      onClick: () => void runTicketActions([record], 'takeover', { reason: '转为人工处理，停止自动回复' }),
    },
    {
      key: 'return_to_ai',
      icon: <RobotOutlined />,
      label: '智能体继续处理',
      disabled: !canReturnToAI(record),
      onClick: () => void runTicketActions([record], 'return_to_ai'),
    },
    { type: 'divider' },
    {
      key: 'close',
      icon: <CloseCircleOutlined />,
      label: '关闭工单',
      disabled: record.status === 'closed',
      onClick: () => openOutcomeModal('close', [record]),
    },
    {
      key: 'reopen',
      icon: <RedoOutlined />,
      label: '重开工单',
      disabled: record.status !== 'closed',
      onClick: () => void runTicketActions([record], 'reopen'),
    },
  ];

  const batchStatusMenuItems: MenuProps['items'] = [
    {
      key: 'mark_resolved',
      icon: <CheckCircleOutlined />,
      label: '标记已解决',
      onClick: () => openOutcomeModal('mark_resolved', visibleSelectedTickets),
    },
    {
      key: 'takeover',
      icon: <StopOutlined />,
      label: '转为人工处理',
      onClick: () => confirmBatchAction('takeover', visibleSelectedTickets),
    },
    {
      key: 'return_to_ai',
      icon: <RobotOutlined />,
      label: '智能体继续处理',
      onClick: () => confirmBatchAction('return_to_ai', visibleSelectedTickets),
    },
    {
      key: 'reopen',
      icon: <RedoOutlined />,
      label: '重开工单',
      onClick: () => confirmBatchAction('reopen', visibleSelectedTickets),
    },
  ];

  const ticketTimeColumn = {
    title: '时间',
    key: 'time',
    width: 108,
    render: (_: unknown, record: Ticket) => {
      const activeAt = record.last_activity_at || record.updated_at || record.created_at;
      return (
        <Tooltip
          title={
            <div>
              <div>创建时间：{formatTicketTime(record.created_at)}</div>
              <div>最近活跃：{formatTicketTime(activeAt)}</div>
            </div>
          }
        >
          <Typography.Text type="secondary" style={{ fontSize: 12, fontVariantNumeric: 'tabular-nums' }}>
            {formatTicketTime(activeAt)}
          </Typography.Text>
        </Tooltip>
      );
    },
  };

  const ticketActionColumn = {
    title: '操作',
    key: 'actions',
    width: 108,
    align: 'right' as const,
    render: (_: unknown, record: Ticket) => (
      <div className="niuma-row-actions" onClick={(e) => e.stopPropagation()}>
        <Tooltip title="进入详情页">
          <Button
            type="text"
            size="small"
            aria-label="进入详情页"
            className="niuma-row-action-btn"
            icon={<ExportOutlined />}
            onClick={() => navigate(`/tickets/${record.id}`)}
          />
        </Tooltip>
        {record.status !== 'closed' ? (
          <Tooltip title="关闭工单">
            <Button
              type="text"
              size="small"
              aria-label="关闭工单"
              className="niuma-row-action-btn niuma-row-action-btn--close"
              icon={<CloseCircleOutlined />}
              onClick={() => openOutcomeModal('close', [record])}
            />
          </Tooltip>
        ) : (
          <Tooltip title="重开工单">
            <Button
              type="text"
              size="small"
              aria-label="重开工单"
              className="niuma-row-action-btn"
              icon={<RedoOutlined />}
              onClick={() => void runTicketActions([record], 'reopen')}
            />
          </Tooltip>
        )}
        <Dropdown menu={{ items: rowStatusMenuItems(record) }} trigger={['click']} placement="bottomRight">
          <Tooltip title="修改状态">
            <Button
              type="text"
              size="small"
              aria-label="修改状态"
              className="niuma-row-action-btn"
              icon={<MoreOutlined />}
            />
          </Tooltip>
        </Dropdown>
      </div>
    ),
  };

  const needsOutcomeConclusion = outcomeModal
    ? (outcomeModal.mode === 'close' && outcomeResolution !== 'resolved') ||
      outcomeModal.tickets.some((tk) => !ticketHasConclusion(tk))
    : false;

  const createTicketMut = useMutation({
    mutationFn: (vals: { title: string; summary?: string; priority: string }) => api.createTicket(projectId, vals),
    onSuccess: (created) => {
      message.success(`工单 ${created.number} 已创建`);
      setNewTicketOpen(false);
      newTicketForm.resetFields();
      qc.invalidateQueries({ queryKey: ['project-tickets', projectId] });
      qc.invalidateQueries({ queryKey: ['tickets'] });
      navigate(`/tickets/${created.id}`);
    },
    onError: (e: Error) => message.error(e.message),
  });

  // Profile & Agent config
  const [profileMD, setProfileMD] = useState('');
  const [cfgForm] = Form.useForm<ProjectAgentConfig>();

  const savedProfile = detail?.project.profile_md;
  const savedAgentConfig = detail?.project.agent_config;
  useEffect(() => {
    setProfileMD(savedProfile || '');
  }, [projectId, savedProfile]);
  useEffect(() => {
    if (savedAgentConfig) {
      const cfg = savedAgentConfig;
      const targets = (cfg.notify_policy as { tech_assist_targets?: TechAssistTargetForm[] }).tech_assist_targets;
      cfgForm.setFieldsValue({
        ...cfg,
        // Unset slots are omitted by the API (omitempty). '' selects the inherit option instead of a blank box.
        models: {
          default: cfg.models?.default ?? '',
          role_fallback_profiles: Object.fromEntries(CHAT_SCENARIOS.map(({ key }) => [key, cfg.models?.role_fallback_profiles?.[key] ?? []])),
          dispatcher: cfg.models?.dispatcher ?? '',
          dws_correlation: cfg.models?.dws_correlation ?? '',
          ticket: cfg.models?.ticket ?? '',
          curator: cfg.models?.curator ?? '',
          memory_reflect: cfg.models?.memory_reflect ?? '',
          kb_migrator: cfg.models?.kb_migrator ?? '',
          vision: cfg.models?.vision ?? '',
          ocr: cfg.models?.ocr ?? '',
          asr: cfg.models?.asr ?? '',
          rerank: cfg.models?.rerank ?? '',
        },
        notify_policy: {
          ...cfg.notify_policy,
          tech_assist_targets: Array.isArray(targets) ? blankTechAssistTargetSecrets(targets) : undefined,
        },
      });
    }
  }, [projectId, savedAgentConfig, cfgForm]);

  const saveProfileMut = useMutation({
    mutationFn: () => api.updateProjectProfile(projectId, profileMD),
    onSuccess: () => {
      message.success('项目档案已保存');
      qc.invalidateQueries({ queryKey: ['project', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const saveCfgMut = useMutation({
    mutationFn: async () => {
      const vals = await cfgForm.validateFields();
      const notify = {
        ...detail?.project.agent_config.notify_policy,
        ...vals.notify_policy,
      } as ProjectAgentConfig['notify_policy'] & { tech_assist_targets?: TechAssistTargetForm[] };
      delete notify.ticket_event_emails;
      delete notify.ticket_event_webhook_url;
      delete notify.ticket_event_sign_secret;
      delete notify.ticket_event_keyword;
      if (Array.isArray(notify.tech_assist_targets)) {
        notify.tech_assist_targets = sanitizeTechAssistTargets(notify.tech_assist_targets);
      } else {
        delete notify.tech_assist_targets;
      }
      return api.updateAgentConfig(projectId, {
        ...detail?.project.agent_config,
        ...vals,
        models: {
          ...savedAgentConfig?.models,
          ...vals.models,
          role_fallback_profiles: {
            ...savedAgentConfig?.models.role_fallback_profiles,
            ...vals.models?.role_fallback_profiles,
          },
        },
        notify_policy: notify,
      });
    },
    onSuccess: () => {
      message.success('项目配置已保存');
      qc.invalidateQueries({ queryKey: ['project', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  // Role memory
  const [memRole, setMemRole] = useState<AgentRole>('dispatcher');
  const [memContent, setMemContent] = useState('');
  const [memSummary, setMemSummary] = useState('');

  const { data: memData } = useQuery({
    queryKey: ['agent-memory', projectId, memRole],
    queryFn: () => api.getAgentMemory(projectId, memRole),
    enabled: !!projectId && section === 'memory',
  });

  useEffect(() => {
    if (memData) setMemContent(memData.content);
  }, [memData]);

  const saveMemMut = useMutation({
    mutationFn: () => api.saveAgentMemory(projectId, memRole, memContent, memSummary || '更新角色记忆'),
    onSuccess: () => {
      message.success('角色记忆已保存');
      setMemSummary('');
      qc.invalidateQueries({ queryKey: ['agent-memory', projectId, memRole] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', projectId, memRole] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const rollbackMemMut = useMutation({
    mutationFn: (commit: string) => api.rollbackAgentMemory(projectId, memRole, commit),
    onSuccess: (res) => {
      message.success(`已回滚提交 ${res.rolled_back} → ${res.new_commit}`);
      qc.invalidateQueries({ queryKey: ['agent-memory', projectId, memRole] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', projectId, memRole] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const reflectMut = useMutation({
    mutationFn: () => api.triggerMemoryReflect(projectId, memRole),
    onSuccess: (res) => {
      message.success(res.message);
      qc.invalidateQueries({ queryKey: ['agent-memory', projectId, memRole] });
      qc.invalidateQueries({ queryKey: ['agent-memory-changes', projectId, memRole] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const optionsForKind = (kind: ModelKind, includeVisionLLM = false, inheritLabel = '继承系统默认') => [
    { value: '', label: inheritLabel },
    ...Object.entries(sysCfg?.llm.model_profiles ?? {})
      .filter(([, v]) => {
        const k = (v.kind || 'llm') as ModelKind;
        return k === kind || (includeVisionLLM && k === 'llm' && (v.input_modalities?.length ? v.input_modalities.includes('image') : v.supports_vision ?? true));
      })
      .map(([k, v]) => ({ value: k, label: `${k} (${v.provider} / ${v.model})` })),
  ];

  const fallbackOptions = optionsForKind('llm').slice(1);
  const fallbackField = (key: string, label = '备用模型') => (
    <Col xs={24} md={12}>
      <Form.Item name={['models', 'role_fallback_profiles', key]} label={label}>
        <Select mode="multiple" allowClear options={fallbackOptions} placeholder="继承系统备用档位" />
      </Form.Item>
    </Col>
  );

  // Links written before sections became path segments used ?tab=.
  const legacyTab = searchParams.get('tab');
  if (legacyTab && isProjectSection(legacyTab)) {
    return <Navigate to={projectSectionPath(projectId, legacyTab)} replace />;
  }
  if (!rest) return <Navigate to={projectSectionPath(projectId, 'tickets')} replace />;

  if (isLoading) return <Card loading />;
  if (!detail?.project) {
    return (
      <Card>
        <Space direction="vertical">
          <Typography.Text>未找到该项目</Typography.Text>
          <Button onClick={() => navigate('/projects')}>返回项目列表</Button>
        </Space>
      </Card>
    );
  }

  const project = detail.project;

  const pane = (key: ProjectSection, children: ReactNode) =>
    visited.includes(key) ? (
      <div key={`${projectId}:${key}`} hidden={key !== section}>
        {children}
      </div>
    ) : null;

  const settingsSection = isProjectSettingsSection(section) ? section : undefined;

  return (
    <>
      {pane('tickets', (
        <div className={showPreview ? 'niuma-ticket-split' : undefined}>
          <div className={showPreview ? 'niuma-ticket-split__list' : undefined}>
            <Card size="small" className="niuma-table-card niuma-table-card--with-toolbar" styles={{ body: { padding: 0 } }}>
              <TicketToolbar
                compact={compact}
                query={ticketQuery}
                onQueryChange={setTicketQuery}
                status={ticketStatus}
                onStatusChange={(next) => {
                  setTicketStatus(next);
                  if (next === 'closed') setOnlyOpen(false);
                }}
                reporter={ticketReporter}
                onReporterChange={setTicketReporter}
                reporterOptions={reporterOptions}
                onlyOpen={onlyOpen}
                onOnlyOpenChange={(checked) => {
                  setOnlyOpen(checked);
                  if (checked && ticketStatus === 'closed') setTicketStatus('');
                }}
                onCreate={() => setNewTicketOpen(true)}
              />
              {!compact && visibleSelectedTickets.length > 0 && (
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    flexWrap: 'wrap',
                    gap: 8,
                    padding: '8px 16px',
                    background: '#f8fafc',
                    borderBottom: '1px solid var(--niuma-border)',
                  }}
                >
                  <Space size={8}>
                    <Typography.Text style={{ fontSize: 13 }}>
                      已选 <Typography.Text strong>{visibleSelectedTickets.length}</Typography.Text> 项
                    </Typography.Text>
                    <Button type="link" size="small" onClick={() => setSelectedRowKeys([])}>
                      清空
                    </Button>
                  </Space>
                  <Space size={8} wrap>
                    <Button
                      size="small"
                      loading={actionPending}
                      onClick={() => openOutcomeModal('close', visibleSelectedTickets)}
                    >
                      批量关闭
                    </Button>
                    <Dropdown menu={{ items: batchStatusMenuItems }} trigger={['click']} disabled={actionPending}>
                      <Button size="small" loading={actionPending}>
                        批量修改状态 <DownOutlined />
                      </Button>
                    </Dropdown>
                  </Space>
                </div>
              )}
              {/* Column widths include the 16px cell padding of .niuma-table-card--with-toolbar. */}
              {compact ? (
                <MobileTicketList
                  tickets={displayedTickets}
                  loading={ticketsLoading}
                  page={currentTicketPage}
                  pageSize={MOBILE_TICKET_PAGE_SIZE}
                  onPageChange={(next) => {
                    setTicketPage(next);
                    window.scrollTo({ top: 0 });
                  }}
                  onOpen={(tk) => {
                    storeTicketListView(projectId, {
                      query: ticketQuery,
                      status: ticketStatus,
                      reporter: ticketReporter,
                      onlyOpen,
                      page: currentTicketPage,
                      scrollY: window.scrollY,
                    });
                    // A ticket page that is already loaded shows at once and would keep this offset.
                    window.scrollTo({ top: 0 });
                    navigate(`/tickets/${tk.id}`);
                  }}
                  menuItems={rowStatusMenuItems}
                />
              ) : (
                <Table<Ticket>
                  size="small"
                  rowKey="id"
                  tableLayout="fixed"
                  loading={ticketsLoading}
                  dataSource={displayedTickets}
                  rowClassName={(record) => (record.id === previewTicketId ? 'niuma-ticket-row--active' : '')}
                  rowSelection={{
                    selectedRowKeys: visibleSelectedKeys,
                    onChange: (keys) => setSelectedRowKeys(keys as string[]),
                  }}
                  onRow={(record) => ({
                    onClick: (e) => {
                      const target = e.target as HTMLElement;
                      if (target.closest('.niuma-row-actions, .ant-table-selection-column, button, a, .ant-dropdown-trigger')) return;
                      setPreviewTicketId(record.id);
                    },
                    style: { cursor: 'pointer' },
                  })}
                  columns={
                    previewTicketId
                      ? [
                          { title: '编号', dataIndex: 'number', width: 96, ellipsis: true, render: (v: string) => <Typography.Text strong>{v}</Typography.Text> },
                          { title: '标题', dataIndex: 'title', ellipsis: true },
                          { title: '状态', dataIndex: 'status', width: 100, render: (s, item) => <TicketStatusTag status={s} resolution={item.resolution} /> },
                          ticketTimeColumn,
                          ticketActionColumn,
                        ]
                      : [
                          { title: '编号', dataIndex: 'number', width: 96, ellipsis: true, render: (v: string) => <Typography.Text strong>{v}</Typography.Text> },
                          { title: '标题', dataIndex: 'title', ellipsis: true },
                          { title: '来源', width: 220, ellipsis: true, render: (_, item) => <TicketSourceTag source={item.source} /> },
                          { title: '状态', dataIndex: 'status', width: 100, render: (s, item) => <TicketStatusTag status={s} resolution={item.resolution} /> },
                          { title: '模式', dataIndex: 'handling_mode', width: 94, render: (m) => <HandlingModeTag mode={m} /> },
                          { title: '优先级', dataIndex: 'priority', width: 84, render: (v: string) => <PriorityTag priority={v} /> },
                          { title: '上报人', dataIndex: 'reporter_name', width: 96, ellipsis: true, render: (v: string) => v || '-' },
                          ticketTimeColumn,
                          ticketActionColumn,
                        ]
                  }
                />
              )}
            </Card>
          </div>
          <TicketPreviewDrawer
            ticketId={previewTicketId}
            initialTicket={displayedTickets.find((tk) => tk.id === previewTicketId)}
            open={showPreview}
            onClose={() => setPreviewTicketId(null)}
            onOpenFullPage={(id) => {
              setPreviewTicketId(null);
              navigate(`/tickets/${id}`);
            }}
            onQuickAction={handleQuickAction}
            actionPending={actionPending}
          />
        </div>
      ))}

      {/* Remounted on each visit so the topology replays its entrance and flow animations. */}
      {pane(
        'runtime',
        section === 'runtime' ? (
          <Card styles={{ body: { padding: '16px 20px 20px' } }}>
            <ProjectRuntimePanel projectId={projectId} />
          </Card>
        ) : null,
      )}

      {pane('knowledge', <ProjectKBPanel projectId={projectId} projectKey={project.key} />)}

      {pane('repos', <ProjectReposPanel projectId={projectId} readonly={!isSuperAdmin} />)}

      {/* Settings sections share a persistent left menu, like the system settings page. The
          wrapper stays mounted on object sections (hidden) so visited panes keep unsaved
          edits, matching the pane() behavior above. */}
      <div hidden={settingsSection === undefined}>
        <div className={settingsSection ? 'niuma-settings-layout' : undefined}>
          {settingsSection && (
            <nav className="niuma-settings-menu" aria-label="项目设置">
              {PROJECT_SETTINGS_SECTIONS.map((item) => (
                <NavLink
                  key={item.key}
                  to={projectSectionPath(projectId, item.key)}
                  className={`niuma-settings-menu-item${item.key === settingsSection ? ' is-active' : ''}`}
                  aria-current={item.key === settingsSection ? 'page' : undefined}
                >
                  {item.label}
                </NavLink>
              ))}
            </nav>
          )}
          <div className="niuma-settings-body">
            {pane('im', (
              <Card title="IM 接入" styles={{ body: { padding: '18px 20px 20px' } }}>
                {isSuperAdmin ? <ProjectIMAccounts projectId={project.id} /> : (
                  <Typography.Text type="secondary">项目接入账号由系统管理员配置。</Typography.Text>
                )}
              </Card>
            ))}

      {pane('notifications', <ProjectTicketNotifications project={project} readOnly={!isSuperAdmin} />)}

      {pane('profile', (
        <Space direction="vertical" size="large" style={{ width: '100%' }}>
          <Card
            title="项目档案"
            extra={
              isSuperAdmin ? (
                <Button type="primary" icon={<SaveOutlined />} loading={saveProfileMut.isPending} onClick={() => saveProfileMut.mutate()}>
                  保存项目档案
                </Button>
              ) : undefined
            }
          >
            <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
              记录本项目的业务简介、模块划分、术语和部署说明，供排查与总结时参考。
            </Typography.Paragraph>
            <CodeEditor
              language="markdown"
              minHeight={360}
              value={profileMD}
              readOnly={!isSuperAdmin}
              onChange={setProfileMD}
            />
          </Card>
          {isSuperAdmin && <ProjectLifecycleSettings key={detail.project.id} project={detail.project} />}
        </Space>
      ))}

      {pane('config', (
        <Card
          title="Agent 设置"
          extra={
            isSuperAdmin ? (
              <Button type="primary" icon={<SaveOutlined />} loading={saveCfgMut.isPending} onClick={() => saveCfgMut.mutate()}>
                保存 Agent 设置
              </Button>
            ) : undefined
          }
        >
          <ConfigProvider componentDisabled={!isSuperAdmin}>
            <Form form={cfgForm} layout="vertical">
              <Alert
                type="info"
                showIcon
                style={{ marginBottom: 16 }}
                message={
                  <span>
                    下面按 Agent 分开。模型档位在 <Link to="/system">系统设置 → 模型配置</Link> 维护。上下文压缩和单次模型调用超时对调度、工单、知识库迁移共用；沙箱资源对工单和知识库迁移共用，均在{' '}
                    <Link to="/system">系统设置 → 执行与运行</Link>。
                  </span>
                }
              />
              <Row gutter={16}>
                <Col xs={24} md={12}>
                  <Form.Item name={['models', 'default']} label="项目默认对话模型（各 Agent 未单独指定时使用）">
                    <Select options={optionsForKind('llm')} />
                  </Form.Item>
                </Col>
              </Row>
              <Card size="small" title="当前生效模型" style={{ marginBottom: 16 }}>
                <Space wrap>
                  {Object.entries(detail.resolved_models ?? {}).map(([role, info]) => (
                    <Tag key={role} color="geekblue">
                      {role}: {info.profile_name} ({info.profile.model})
                    </Tag>
                  ))}
                </Space>
              </Card>
              <Tabs
                size="small"
                destroyInactiveTabPane={false}
                items={[
                  {
                    key: 'dispatcher',
                    label: '调度 Agent',
                    children: (
                      <Row gutter={16}>
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'dispatcher']} label="模型档位">
                            <Select options={optionsForKind('llm', false, '继承项目默认')} />
                          </Form.Item>
                        </Col>
                        {fallbackField('dispatcher')}
                        {fallbackField('duty_chat', '机器人对话备用模型')}
                        {fallbackField('ticket_symptom', '工单现象修订备用模型')}
                        {fallbackField('ticket_public_finding', '工单研判发布备用模型')}
                        <AgentSectionTitle title="调度上下文回溯" hint="主动 @ 机器人或私聊时读取近期消息，默认回看 60 分钟、最多 200 条。" />
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['dispatcher', 'lookback_minutes']} label="回溯时间窗 (分钟)">
                            <InputNumber min={5} max={1440} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['dispatcher', 'lookback_max_messages']} label="回溯最多消息数">
                            <InputNumber min={10} max={500} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <AgentSectionTitle title="单次运行预算" />
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['dispatcher', 'max_steps_per_run']} label="单次最大步数">
                            <InputNumber min={4} max={40} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['dispatcher', 'max_seconds_per_run']} label="单次最长时长 (秒)">
                            <InputNumber min={30} max={600} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['dispatcher', 'max_tokens_per_run']} label="单次 Token 上限">
                            <InputNumber min={8000} max={1000000} step={10000} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <AgentSectionTitle title="消息归属" hint="决定未 @ 的后续消息是归入已有工单，还是留给模型判断。" />
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['correlation', 'affinity_window_minutes']} label="同人消息归属窗 (分钟)">
                            <InputNumber min={5} max={180} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['correlation', 'answer_window_minutes']} label="回答追问窗 (分钟)">
                            <InputNumber min={15} max={720} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['correlation', 'auto_attach_min_score']} label="自动归入阈值">
                            <InputNumber min={0.5} max={1} step={0.05} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['correlation', 'file_lead_window_minutes']} label="文件邻近归属窗 (分钟)" extra="尚未实现，保存后不会改变归属">
                            <InputNumber min={1} max={60} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                      </Row>
                    ),
                  },
                  {
                    key: 'dws_correlation',
                    label: 'DWS 消息关联',
                    children: (
                      <Row gutter={16}>
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'dws_correlation']} label="模型档位" extra="用于启用 DWS 的钉钉群。关联候选为最近 4 小时有群内互动的工单。">
                            <Select options={optionsForKind('llm', false, '继承项目默认')} />
                          </Form.Item>
                        </Col>
                        {fallbackField('dws_correlation')}
                      </Row>
                    ),
                  },
                  {
                    key: 'ticket',
                    label: '工单 Agent',
                    children: (
                      <Row gutter={16}>
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'ticket']} label="模型档位">
                            <Select options={optionsForKind('llm', false, '继承项目默认')} />
                          </Form.Item>
                        </Col>
                        {fallbackField('ticket')}
                        <AgentSectionTitle title="附件理解" hint="对话模型原生支持的模态直接发给模型。其余模态可使用对应工具，未指定档位时继承系统设置。" />
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['models', 'vision']} label="视觉理解">
                            <Select options={optionsForKind('vision', true, '未接入（暂不生效）')} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['models', 'ocr']} label="OCR 识别">
                            <Select options={optionsForKind('ocr', false, '继承系统默认（默认使用内置 OCR）')} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['models', 'asr']} label="语音转写">
                            <Select options={optionsForKind('asr', false, '继承系统默认')} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['models', 'rerank']} label="检索重排">
                            <Select options={optionsForKind('rerank', false, '继承系统默认')} />
                          </Form.Item>
                        </Col>
                        <AgentSectionTitle
                          title="运行预算"
                          hint="每轮自动排查最长 20 分钟，触限后另行生成交接。并发是本项目同时运行的工单数。"
                        />
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['ticket_agent', 'max_concurrent']} label="本项目最大并发">
                            <InputNumber min={1} max={20} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['sandbox', 'image']} label="沙箱镜像（留空继承系统）">
                            <Input placeholder="留空使用系统默认镜像" />
                          </Form.Item>
                        </Col>
                        <Col span={24}>
                          <Form.Item name={['ticket_agent', 'extra_prompt']} label="排查附加提示词">
                            <CodeEditor minHeight={120} readOnly={!isSuperAdmin} placeholder="补充本项目的排查关注点、日志目录约定等..." />
                          </Form.Item>
                        </Col>
                        <AgentSectionTitle title="工单生命周期" hint="只有两条自动关闭会执行。其余三项尚未接入。" />
                        <Col xs={24} sm={12} lg={6}>
                          <Form.Item name={['lifecycle', 'waiting_info_autoclose_hours']} label="待补充自动关闭 (小时)">
                            <InputNumber min={12} max={720} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} lg={6}>
                          <Form.Item name={['lifecycle', 'answered_autoclose_days']} label="已答复自动关闭 (天)">
                            <InputNumber min={1} max={30} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} lg={6}>
                          <Form.Item name={['lifecycle', 'intake_ttl_minutes']} label="受理线索作废 (分钟)" extra="尚未实现">
                            <InputNumber min={15} max={720} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} lg={6}>
                          <Form.Item name={['lifecycle', 'followup_after_hours']} label="待补充提醒 (小时)" extra="尚未实现">
                            <InputNumber min={1} max={168} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} lg={6}>
                          <Form.Item name={['lifecycle', 'max_investigation_minutes']} label="排查超时兜底 (分钟)" extra="尚未实现">
                            <InputNumber min={10} max={240} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <AgentSectionTitle title="通知" hint="工单 Agent 请求技术协助、转人工或确认缺陷时使用。去重窗口实际读系统设置，不读这里。" />
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['notify_policy', 'tech_assist_timeout_minutes']} label="技术协助超时 (分钟)">
                            <InputNumber min={5} max={480} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['notify_policy', 'tech_assist_on_timeout']} label="技术协助超时策略">
                            <Select
                              options={[
                                { value: 'remind_only', label: '仅发送催办提醒（推荐）' },
                                { value: 'escalate', label: '自动转人工处理' },
                              ]}
                            />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['notify_policy', 'dedupe_minutes']} label="通知去重窗口 (分钟)" extra="尚未使用，实际以系统设置为准">
                            <InputNumber min={1} max={120} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item name={['notify_policy', 'escalation_webhook_url']} label="转人工通知 Webhook">
                            <Input placeholder="https://oapi.dingtalk.com/robot/send?access_token=..." />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item name={['notify_policy', 'tech_assist_webhook_url']} label="技术协助通知 Webhook">
                            <Input placeholder="留空沿用转人工 Webhook" />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item name={['notify_policy', 'issue_confirmed_webhook_url']} label="已确认缺陷通知 Webhook">
                            <Input placeholder="留空沿用转人工 Webhook" />
                          </Form.Item>
                        </Col>
                        <Col xs={24} md={12}>
                          <Form.Item name={['notify_policy', 'notify_emails']} label="通知邮箱（逗号分隔）">
                            <Input placeholder="dev1@corp.com, lead@corp.com" />
                          </Form.Item>
                        </Col>
                        <TechAssistTargetsField />
                      </Row>
                    ),
                  },
                  {
                    key: 'curator',
                    label: '总结 Agent',
                    children: (
                      <Row gutter={16}>
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'curator']} label="模型档位">
                            <Select options={optionsForKind('llm', false, '继承项目默认')} />
                          </Form.Item>
                        </Col>
                        {fallbackField('curator')}
                        {fallbackField('recurring_ticket_review', '重复工单复盘备用模型')}
                        <AgentSectionTitle title="关闭工单后的知识提炼" hint="工单关闭后立即提炼。定时 Cron 还没接入。" />
                        <Col xs={24} sm={12} lg={6}>
                          <Form.Item name={['curator', 'enabled']} label="启用总结" valuePropName="checked">
                            <Switch />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} lg={6}>
                          <Form.Item name={['curator', 'learn_from_auto_closed']} label="学习自动关闭的工单" valuePropName="checked">
                            <Switch />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['curator', 'nightly_cron']} label="知识整理定时 (Cron)" extra="尚未按此 Cron 执行">
                            <Input placeholder="0 2 * * *" />
                          </Form.Item>
                        </Col>
                      </Row>
                    ),
                  },
                  {
                    key: 'memory',
                    label: '记忆反思',
                    children: (
                      <Row gutter={16}>
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'memory_reflect']} label="模型档位">
                            <Select options={optionsForKind('llm', false, '继承项目默认')} />
                          </Form.Item>
                        </Col>
                        {fallbackField('memory_reflect')}
                        <AgentSectionTitle title="角色记忆" hint="打开后按下面的 Cron 更新调度、工单和总结角色的 Learned 区块。" />
                        <Col xs={24} sm={12} lg={6}>
                          <Form.Item name={['memory', 'auto_reflect_enabled']} label="启用自动记忆反思" valuePropName="checked">
                            <Switch />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['memory', 'max_chars_per_role']} label="单角色记忆字数上限">
                            <InputNumber min={1000} max={20000} step={500} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['memory', 'reflect_cron']} label="记忆反思定时 (Cron)" extra="五段式，按服务器时区，留空为 0 3 * * *；可用 TZ=Asia/Shanghai 前缀指定时区">
                            <Input placeholder="0 3 * * *" />
                          </Form.Item>
                        </Col>
                      </Row>
                    ),
                  },
                  {
                    key: 'kb_migrator',
                    label: '知识库迁移',
                    children: (
                      <Row gutter={16}>
                        <Col xs={24} md={12}>
                          <Form.Item name={['models', 'kb_migrator']} label="模型档位" extra="留空时使用系统知识库迁移档位或沿用总结 Agent。">
                            <Select options={optionsForKind('llm', false, '继承系统设置')} />
                          </Form.Item>
                        </Col>
                        {fallbackField('kb_migrator')}
                        <AgentSectionTitle
                          title="导入运行预算"
                          hint="上传知识库压缩包时使用。解压体积和文件数在系统设置 → 接入与通知。"
                        />
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['kb_migrator', 'max_steps_per_run']} label="单次最大步数">
                            <InputNumber min={10} max={200} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['kb_migrator', 'max_tokens_per_run']} label="单次 Token 上限">
                            <InputNumber min={100000} max={5000000} step={100000} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                        <Col xs={24} sm={12} md={8}>
                          <Form.Item name={['kb_migrator', 'max_minutes_per_run']} label="单次最长时长 (分钟)">
                            <InputNumber min={5} max={120} style={{ width: '100%' }} />
                          </Form.Item>
                        </Col>
                      </Row>
                    ),
                  },
                ]}
              />
            </Form>
          </ConfigProvider>
        </Card>
      ))}

      {pane('memory', (
        <Card
          title="角色记忆"
          extra={
            isSuperAdmin ? (
              <Button icon={<SyncOutlined />} loading={reflectMut.isPending} onClick={() => reflectMut.mutate()}>
                立即反思
              </Button>
            ) : undefined
          }
        >
          <Space direction="vertical" style={{ width: '100%' }} size={12}>
            <Space>
              <Typography.Text strong>角色：</Typography.Text>
              <Select<AgentRole>
                value={memRole}
                onChange={setMemRole}
                style={{ width: 200 }}
                options={(['dispatcher', 'ticket', 'curator'] as AgentRole[]).map((r) => ({
                  value: r,
                  label: ROLE_LABELS[r],
                }))}
              />
            </Space>

            <CodeEditor
              language="markdown"
              minHeight={320}
              value={memContent}
              readOnly={!isSuperAdmin}
              onChange={setMemContent}
            />

            {isSuperAdmin && (
              <Row gutter={12}>
                <Col flex="auto">
                  <Input
                    placeholder="修改说明"
                    value={memSummary}
                    onChange={(e) => setMemSummary(e.target.value)}
                  />
                </Col>
                <Col>
                  <Button type="primary" loading={saveMemMut.isPending} onClick={() => saveMemMut.mutate()}>
                    保存记忆
                  </Button>
                </Col>
              </Row>
            )}

            <MemoryChangeHistory
              projectId={project.id}
              role={memRole}
              canRollback={isSuperAdmin}
              rollingBackCommit={rollbackMemMut.isPending ? rollbackMemMut.variables : undefined}
              onRollback={(commit) => rollbackMemMut.mutate(commit)}
            />
          </Space>
        </Card>
      ))}
          </div>
        </div>
      </div>

      {section === null && (
        <Card>
          <Space direction="vertical">
            <Typography.Text>项目里没有这个分区</Typography.Text>
            <Button onClick={() => navigate(projectSectionPath(projectId, 'tickets'))}>返回项目工单</Button>
          </Space>
        </Card>
      )}

      <Modal
        title={`新建工单 · ${project.name}`}
        open={newTicketOpen}
        okText="创建"
        confirmLoading={createTicketMut.isPending}
        onOk={() => newTicketForm.submit()}
        onCancel={() => {
          setNewTicketOpen(false);
          newTicketForm.resetFields();
        }}
      >
        <Form
          form={newTicketForm}
          layout="vertical"
          initialValues={{ priority: 'P3' }}
          onFinish={(vals) => createTicketMut.mutate(vals)}
        >
          <Form.Item name="title" label="标题" rules={[{ required: true, message: '请输入工单标题' }]}>
            <Input placeholder="简要描述遇到的问题" />
          </Form.Item>
          <Form.Item name="priority" label="优先级" rules={[{ required: true }]}>
            <Select
              options={priorityLevels.map((item) => ({
                value: item.value,
                label: `${item.value} ${item.name}：${item.rule}`,
              }))}
            />
          </Form.Item>
          <Form.Item name="summary" label="问题描述">
            <CodeEditor minHeight={140} placeholder="补充现象、复现步骤、报错信息等..." />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title={
          outcomeModal
            ? outcomeModal.mode === 'close'
              ? outcomeModal.tickets.length > 1
                ? `批量关闭工单（${outcomeModal.tickets.length} 个）`
                : `关闭工单 · ${outcomeModal.tickets[0]?.number ?? ''}`
              : outcomeModal.tickets.length > 1
                ? `批量标记已解决（${outcomeModal.tickets.length} 个）`
                : `标记已解决 · ${outcomeModal.tickets[0]?.number ?? ''}`
            : ''
        }
        open={Boolean(outcomeModal)}
        okText={outcomeModal?.mode === 'close' ? '保存并关闭' : '确认已解决'}
        confirmLoading={actionPending}
        onOk={() => outcomeForm.submit()}
        onCancel={() => {
          setOutcomeModal(null);
          outcomeForm.resetFields();
        }}
      >
        <Form
          form={outcomeForm}
          layout="vertical"
          initialValues={{ resolution: 'resolved' }}
          onFinish={async (vals) => {
            if (!outcomeModal) return;
            const resolution = outcomeModal.mode === 'mark_resolved' ? 'resolved' : vals.resolution || 'resolved';
            const note = vals.human_conclusion_md?.trim() || undefined;
            const ok = await runTicketActions(outcomeModal.tickets, outcomeModal.mode, {
              outcome: { resolution, human_conclusion_md: note },
            });
            if (ok) {
              setOutcomeModal(null);
              outcomeForm.resetFields();
            }
          }}
        >
          {outcomeModal?.mode === 'close' && (
            <Form.Item name="resolution" label="处理结果" rules={[{ required: true }]}>
              <Select
                options={[
                  { value: 'resolved', label: '已解决' },
                  { value: 'unresolved', label: '未解决关闭' },
                  { value: 'duplicate', label: '重复工单' },
                  { value: 'invalid', label: '无效问题' },
                ]}
              />
            </Form.Item>
          )}
          <Form.Item
            name="human_conclusion_md"
            label="处理结论"
            rules={
              needsOutcomeConclusion
                ? [{ required: true, whitespace: true, message: '请填写处理结论' }]
                : undefined
            }
            extra={
              needsOutcomeConclusion
                ? '所选工单中存在尚无结论的工单，或非“已解决”关闭，需填写处理结论。'
                : '留空则沿用工单已有结论。'
            }
          >
            <Input.TextArea rows={3} placeholder="说明解决方式、原因或备注..." />
          </Form.Item>
        </Form>
      </Modal>
    </>
  );
}
