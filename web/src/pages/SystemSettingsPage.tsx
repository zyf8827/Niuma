import {
  ApiOutlined,
  CheckCircleOutlined,
  CloseCircleOutlined,
  CopyOutlined,
  DeleteOutlined,
  EditOutlined,
  PlusOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  SaveOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  AutoComplete,
  Button,
  Card,
  Col,
  Descriptions,
  Drawer,
  Dropdown,
  Form,
  Grid,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Row,
  Segmented,
  Select,
  Space,
  Switch,
  Table,
  Tabs,
  Tag,
  Typography,
  message,
} from 'antd';
import { useEffect, useState } from 'react';
import { api } from '../api/client';
import { CHAT_SCENARIOS } from '../modelScenarios';
import { AccountsPanel } from '../components/AccountsPanel';
import { ModelUsagePanel } from '../components/ModelUsagePanel';
import { CodeEditor } from '../components/CodeEditor';
import { DwsAuthPanel } from '../components/DwsAuthPanel';
import { LDAPSettingsButton } from '../components/LDAPSettingsButton';
import { PageHead } from '../components/PageHead';
import type {
  InputModality,
  ModelKind,
  ModelProfile,
  ModelTestResponse,
  SandboxCheckReport,
  SystemConfigPayload,
  ThinkingReplay,
} from '../types/domain';

interface ProviderRow {
  key: string;
  preset: string;
  name: string;
  base_url: string;
  api_key_env: string;
  api_key: string;
  has_api_key: boolean;
}

interface ProfileRow {
  key: string;
  kind: ModelKind;
  provider: string;
  model: string;
  max_context?: number;
  supports_vision?: boolean;
  input_modalities?: InputModality[];
  thinking_replay?: ThinkingReplay;
  dims?: number;
  params?: Record<string, unknown>;
  fallback?: string[];
}

const INPUT_MODALITIES: { value: InputModality; label: string }[] = [
  { value: 'image', label: '图片' },
  { value: 'audio', label: '音频' },
  { value: 'video', label: '视频' },
];

const PROVIDER_PRESETS = [
  { key: 'dashscope', name: '阿里云百炼 (DashScope)', base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1', api_key_env: 'DASHSCOPE_API_KEY', models: ['qwen3.7-max', 'qwen3.7-plus', 'qwen-plus', 'qwen-max', 'qwen-flash'] },
  { key: 'ark', name: '火山方舟 (字节跳动)', base_url: 'https://ark.cn-beijing.volces.com/api/v3', api_key_env: 'ARK_API_KEY', models: ['doubao-seed-2-1-pro-260915', 'doubao-seed-2-1-lite-260915'] },
  { key: 'deepseek', name: 'DeepSeek', base_url: 'https://api.deepseek.com/v1', api_key_env: 'DEEPSEEK_API_KEY', models: ['deepseek-flash', 'deepseek-v4-pro'] },
  { key: 'mimo_coding', name: '小米 MiMo Token Plan', base_url: 'https://token-plan-cn.xiaomimimo.com/v1', api_key_env: 'MIMO_CODING_API_KEY', models: ['mimo-v2.6-flash', 'mimo-v2.6-pro', 'mimo-v2.6-pro-ultraspeed'] },
  { key: 'glm_coding', name: '智谱 GLM Coding Plan', base_url: 'https://open.bigmodel.cn/api/coding/paas/v4', api_key_env: 'GLM_API_KEY', models: ['glm-5.4', 'glm-5.3', 'glm-5.3-flash'] },
  { key: 'kimi_coding', name: 'Kimi Coding Plan', base_url: 'https://api.kimi.com/coding/v1', api_key_env: 'KIMI_CODING_API_KEY', models: ['kimi-for-coding', 'kimi-for-coding-highspeed', 'k3.1-pro'] },
  { key: 'mimo', name: '小米 MiMo', base_url: 'https://api.xiaomimimo.com/v1', api_key_env: 'MIMO_API_KEY', models: ['mimo-v2.6-flash', 'mimo-v2.6-pro'] },
  { key: 'kimi', name: 'Kimi 开放平台', base_url: 'https://api.moonshot.cn/v1', api_key_env: 'MOONSHOT_API_KEY', models: ['kimi-k2.5', 'kimi-k2.6'] },
];

function providerPreset(provider: ProviderRow) {
  return PROVIDER_PRESETS.find((preset) => preset.key === provider.preset);
}

function inferProviderPreset(key: string, baseURL: string) {
  if (key === 'mimo' && baseURL.trim().replace(/\/+$/, '') === 'https://token-plan-cn.xiaomimimo.com/v1') return 'mimo_coding';
  return PROVIDER_PRESETS.some((preset) => preset.key === key) ? key : '';
}

const MODEL_KIND_META: Array<{ kind: ModelKind; label: string; hint: string }> = [
  { kind: 'llm', label: '对话大模型', hint: '用于调度、工单排查、知识总结与记忆反思，可声明支持的输入模态。' },
  { kind: 'vision', label: '视觉理解', hint: '当前版本未接入，图片理解由主对话模型的多模态能力完成。' },
  { kind: 'ocr', label: 'OCR 识别', hint: '可选。未配置时默认使用内置离线 OCR。' },
  { kind: 'asr', label: '语音转写', hint: '为不支持音频输入的工单模型提供语音转写工具。' },
  { kind: 'embedding', label: '向量嵌入', hint: '知识库检索始终使用词法检索；当前仅用于附图相似检索，且向量索引尚未写入。' },
  { kind: 'rerank', label: '检索重排', hint: '当前版本未接入，配置后暂不生效。' },
];

const PARAM_PRESETS: Array<{ key: string; label: string; value: Record<string, unknown> }> = [
  {
    key: 'qwen_thinking',
    label: '阿里云百炼 · Qwen 思考模式',
    value: { enable_thinking: true },
  },
  {
    key: 'deepseek_thinking',
    label: 'DeepSeek · 思考模式（high）',
    value: { thinking: { type: 'enabled' }, reasoning_effort: 'high' },
  },
  {
    key: 'mimo_glm_kimi_thinking',
    label: 'MiMo V2 / GLM / Kimi K2.5–K2.6 · 思考模式',
    value: { thinking: { type: 'enabled' } },
  },
  {
    key: 'openai_reasoning',
    label: 'OpenAI GPT-5 · 推理深度（medium）',
    value: { reasoning_effort: 'medium' },
  },
  {
    key: 'vllm_thinking',
    label: 'vLLM / SGLang · 思考开关',
    value: { chat_template_kwargs: { enable_thinking: true } },
  },
  {
    key: 'low_temp',
    label: '稳健排查（低随机性）',
    value: { temperature: 0.2, top_p: 0.9 },
  },
];

function formatParamsJSON(params?: Record<string, unknown>): string {
  if (!params || Object.keys(params).length === 0) return '{}';
  return JSON.stringify(params, null, 2);
}

function parseParamsJSON(raw: string): { ok: true; value?: Record<string, unknown> } | { ok: false; error: string } {
  const trimmed = raw.trim();
  if (!trimmed || trimmed === '{}') return { ok: true, value: undefined };
  try {
    const parsed = JSON.parse(trimmed);
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return { ok: false, error: '请求参数必须是一个 JSON 对象，例如 {"temperature": 0.2}' };
    }
    return { ok: true, value: parsed as Record<string, unknown> };
  } catch (e) {
    return { ok: false, error: `JSON 格式错误：${e instanceof Error ? e.message : String(e)}` };
  }
}

export function SystemSettingsPage() {
  const qc = useQueryClient();
  const { data, isLoading } = useQuery({ queryKey: ['system-config'], queryFn: api.getSystemConfig });
  const [form] = Form.useForm();
  const [clearSMTPPassword, setClearSMTPPassword] = useState(false);
  const screens = Grid.useBreakpoint();
  const tabPosition = screens.md === false ? 'top' : 'left';
  const watchedDwsConfigDir = Form.useWatch(['channel', 'dws_config_dir'], form) as string | undefined;
  const [checkReport, setCheckReport] = useState<SandboxCheckReport | null>(null);
  const [providers, setProviders] = useState<ProviderRow[]>([]);
  const [providerEditor, setProviderEditor] = useState<{ index: number; row: ProviderRow } | null>(null);
  const [profiles, setProfiles] = useState<ProfileRow[]>([]);
  const [activeKind, setActiveKind] = useState<ModelKind>('llm');

  // Model Drawer editor state
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [editingIdx, setEditingIdx] = useState<number | null>(null);
  const [draft, setDraft] = useState<ProfileRow>({
    key: '',
    kind: 'llm',
    provider: 'dashscope',
    model: '',
    max_context: 128000,
  });
  const [draftParamsText, setDraftParamsText] = useState('{}');
  const [draftParamsErr, setDraftParamsErr] = useState<string | null>(null);
  const [drawerTestRes, setDrawerTestRes] = useState<ModelTestResponse | null>(null);
  const [testingRowIdx, setTestingRowIdx] = useState<number | null>(null);

  useEffect(() => {
    if (!data) return;
    setClearSMTPPassword(false);
    form.setFieldsValue({
      llm_default: data.llm.default_model_profile,
      default_fallback_profiles: data.llm.default_fallback_profiles ?? [],
      role_fallback_profiles: Object.fromEntries(CHAT_SCENARIOS.map(({ key }) => [key, data.llm.role_fallback_profiles?.[key] ?? []])),
      role_dispatcher: data.llm.role_default_profiles?.dispatcher ?? '',
      role_duty_chat: data.llm.role_default_profiles?.duty_chat ?? '',
      role_dws_correlation: data.llm.role_default_profiles?.dws_correlation ?? '',
      role_ticket: data.llm.role_default_profiles?.ticket ?? '',
      role_curator: data.llm.role_default_profiles?.curator ?? '',
      role_memory_reflect: data.llm.role_default_profiles?.memory_reflect ?? '',
      role_kb_migrator: data.llm.role_default_profiles?.kb_migrator ?? '',
      role_vision: data.llm.role_default_profiles?.vision ?? '',
      role_ocr: data.llm.role_default_profiles?.ocr ?? '',
      role_asr: data.llm.role_default_profiles?.asr ?? '',
      role_embedding: data.llm.role_default_profiles?.embedding ?? '',
      role_rerank: data.llm.role_default_profiles?.rerank ?? '',
      server: { public_base_url: data.server?.public_base_url ?? '' },
      sandbox: data.sandbox,
      channel: data.channel,
      harness: data.harness,
      notify: { ...data.notify, smtp_password: '' },
      retention: data.retention,
    });
    setProviders(
      Object.entries(data.llm.providers ?? {}).map(([key, v]) => ({
        key,
        preset: v.preset ?? inferProviderPreset(key, v.base_url ?? ''),
        name: v.name ?? '',
        base_url: v.base_url ?? '',
        api_key_env: v.api_key_env ?? '',
        api_key: '',
        has_api_key: Boolean(v.has_api_key),
      })),
    );
    setProfiles(
      Object.entries(data.llm.model_profiles ?? {}).map(([key, v]) => ({
        key,
        kind: (v.kind || 'llm') as ModelKind,
        provider: v.provider,
        model: v.model,
        max_context: v.max_context ?? (v.kind === 'llm' || !v.kind ? 128000 : undefined),
        supports_vision: v.supports_vision,
        input_modalities: v.input_modalities,
        thinking_replay: v.thinking_replay,
        dims: v.dims,
        params: v.params,
        fallback: v.fallback,
      })),
    );
  }, [data, form]);

  const toModelProfile = (p: ProfileRow): ModelProfile => {
    const next: ModelProfile = {
      ...(p.fallback?.length ? { fallback: p.fallback } : {}),
      kind: p.kind,
      provider: p.provider.trim(),
      model: p.model.trim(),
    };
    if (p.kind === 'llm') {
      next.max_context = Number(p.max_context) || 128000;
      next.supports_vision = p.supports_vision;
      next.input_modalities = p.input_modalities;
      next.thinking_replay = p.thinking_replay;
    } else if (p.kind === 'embedding') {
      if (p.dims && p.dims > 0) next.dims = Number(p.dims);
    } else if (p.max_context && p.max_context > 0) {
      next.max_context = Number(p.max_context);
    }
    if (p.params && Object.keys(p.params).length > 0) {
      next.params = p.params;
    }
    return next;
  };

  const buildPayload = async (): Promise<Partial<SystemConfigPayload>> => {
    const v = await form.validateFields();
    const provMap: SystemConfigPayload['llm']['providers'] = {};
    for (const p of providers) {
      const k = p.key.trim();
      if (!k) throw new Error('请填写供应商标识');
      if (!p.preset && PROVIDER_PRESETS.some((preset) => preset.key === k)) {
        throw new Error(`供应商标识 ${k} 已保留给内置供应商`);
      }
      if (Object.hasOwn(provMap, k)) throw new Error(`供应商标识 ${k} 已存在`);
      provMap[k] = {
        name: p.name.trim(),
        ...(p.preset ? { preset: p.preset } : {}),
        base_url: p.base_url.trim(),
        api_key_env: p.api_key_env.trim(),
        ...(p.api_key.trim() ? { api_key: p.api_key.trim() } : {}),
      };
    }
    const profMap: Record<string, ModelProfile> = {};
    for (const p of profiles) {
      const k = p.key.trim();
      if (!k) continue;
      profMap[k] = toModelProfile(p);
    }
    return {
      server: { public_base_url: (v.server?.public_base_url ?? '').trim() },
      llm: {
        default_model_profile: v.llm_default ?? '',
        default_fallback_profiles: v.default_fallback_profiles ?? [],
        role_fallback_profiles: Object.fromEntries(CHAT_SCENARIOS.flatMap(({ key }) => {
          const names: string[] | undefined = v.role_fallback_profiles?.[key];
          return names?.length ? [[key, names]] : [];
        })),
        role_default_profiles: {
          dispatcher: v.role_dispatcher ?? '',
          duty_chat: v.role_duty_chat ?? '',
          dws_correlation: v.role_dws_correlation ?? '',
          ticket: v.role_ticket ?? '',
          curator: v.role_curator ?? '',
          memory_reflect: v.role_memory_reflect ?? '',
          kb_migrator: v.role_kb_migrator ?? '',
          vision: v.role_vision ?? '',
          ocr: v.role_ocr ?? '',
          asr: v.role_asr ?? '',
          embedding: v.role_embedding ?? '',
          rerank: v.role_rerank ?? '',
        },
        providers: provMap,
        model_profiles: profMap,
      },
      sandbox: v.sandbox,
      channel: (() => {
        const ch: SystemConfigPayload['channel'] = {
          ...(data?.channel ?? {}),
          ...(v.channel ?? {}),
        };
        return ch;
      })(),
      harness: v.harness,
      notify: v.notify && {
        ...v.notify,
        smtp_password: clearSMTPPassword ? '' : v.notify.smtp_password || undefined,
      },
      retention: v.retention,
    };
  };

  const isEmbeddingChanged = (nextLLM: NonNullable<Partial<SystemConfigPayload>['llm']>): boolean => {
    if (!data) return false;
    const prevName = (data.llm.role_default_profiles?.embedding ?? '').trim();
    const nextName = (nextLLM.role_default_profiles?.embedding ?? '').trim();
    if (prevName !== nextName) return true;
    if (!prevName) return false;
    const prevProf = data.llm.model_profiles[prevName];
    const nextProf = nextLLM.model_profiles[nextName];
    if (!prevProf || !nextProf) return true;
    return (
      prevProf.provider !== nextProf.provider ||
      prevProf.model !== nextProf.model ||
      (prevProf.dims ?? 0) !== (nextProf.dims ?? 0) ||
      (data.llm.providers[prevProf.provider]?.base_url ?? '') !== (nextLLM.providers[nextProf.provider]?.base_url ?? '')
    );
  };

  const saveMut = useMutation({
    mutationFn: (payload: Partial<SystemConfigPayload>) => api.updateSystemConfig(payload),
    onSuccess: (res) => {
      form.setFieldValue(['notify', 'smtp_password'], '');
      setClearSMTPPassword(false);
      message.success('系统配置已保存');
      if (res.warnings && res.warnings.length > 0) {
        message.warning(res.warnings.join('；'), 6);
      }
      qc.invalidateQueries({ queryKey: ['system-config'] });
      qc.invalidateQueries({ queryKey: ['system-defaults'] });
      qc.invalidateQueries({ queryKey: ['agent-runtime'] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const handleSave = async () => {
    try {
      const payload = await buildPayload();
      if (payload.llm && isEmbeddingChanged(payload.llm)) {
        Modal.confirm({
          title: '确认修改向量嵌入模型？',
          content: '修改或清空全局向量嵌入模型后，已有向量索引将失效并需要重新构建。确认保存此变更吗？',
          okText: '确认保存',
          cancelText: '取消',
          onOk: () => saveMut.mutate(payload),
        });
        return;
      }
      saveMut.mutate(payload);
    } catch (e) {
      if (e instanceof Error) message.error(e.message);
    }
  };

  const resetMut = useMutation({
    mutationFn: api.resetSystemConfig,
    onSuccess: () => {
      message.success('已恢复默认配置');
      qc.invalidateQueries({ queryKey: ['system-config'] });
      qc.invalidateQueries({ queryKey: ['system-defaults'] });
      qc.invalidateQueries({ queryKey: ['agent-runtime'] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const checkMut = useMutation({
    mutationFn: () => api.checkSandbox(form.getFieldValue(['sandbox', 'default_image'])),
    onSuccess: (rep) => setCheckReport(rep),
    onError: (e: Error) => message.error(e.message),
  });

  const runConnectivityTest = async (row: ProfileRow) => {
    const prov = providers.find((p) => p.key.trim() === row.provider.trim());
    return api.testModel({
      provider_key: row.provider.trim(),
      provider: prov
        ? {
            name: prov.name.trim(),
            base_url: prov.base_url.trim(),
            api_key_env: prov.api_key_env.trim(),
            ...(prov.api_key.trim() ? { api_key: prov.api_key.trim() } : {}),
          }
        : undefined,
      profile: toModelProfile(row),
    });
  };

  const drawerTestMut = useMutation({
    mutationFn: async () => {
      const parsed = parseParamsJSON(draftParamsText);
      if (!parsed.ok) {
        setDraftParamsErr(parsed.error);
        throw new Error(parsed.error);
      }
      setDraftParamsErr(null);
      return runConnectivityTest({ ...draft, params: parsed.value });
    },
    onSuccess: (res) => setDrawerTestRes(res),
    onError: (e: Error) => setDrawerTestRes({ ok: false, latency_ms: 0, error: e.message }),
  });

  const handleRowTest = async (row: ProfileRow, idx: number) => {
    setTestingRowIdx(idx);
    try {
      const res = await runConnectivityTest(row);
      if (res.ok) {
        message.success(`${row.key} 连通正常（${res.latency_ms}ms）：${res.message || res.model}`);
      } else {
        message.error(`${row.key} 测试失败（${res.latency_ms}ms）：${res.error}`);
      }
    } catch (e) {
      message.error(e instanceof Error ? e.message : '测试失败');
    } finally {
      setTestingRowIdx(null);
    }
  };

  const openAddDrawer = (kind: ModelKind) => {
    const defaultProvider = providers[0]?.key || 'dashscope';
    const seq = profiles.filter((p) => p.kind === kind).length + 1;
    const next: ProfileRow = {
      key: `${kind}_${seq}`,
      kind,
      provider: defaultProvider,
      model: '',
      ...(kind === 'llm' ? { max_context: 128000 } : {}),
      ...(kind === 'embedding' ? { dims: 1024 } : {}),
    };
    setEditingIdx(null);
    setDraft(next);
    setDraftParamsText('{}');
    setDraftParamsErr(null);
    setDrawerTestRes(null);
    setDrawerOpen(true);
  };

  const openEditDrawer = (row: ProfileRow, idx: number) => {
    setEditingIdx(idx);
    setDraft({ ...row });
    setDraftParamsText(formatParamsJSON(row.params));
    setDraftParamsErr(null);
    setDrawerTestRes(null);
    setDrawerOpen(true);
  };

  const duplicateProfile = (row: ProfileRow) => {
    const copyKey = `${row.key}_copy`;
    setProfiles((arr) => [...arr, { ...row, key: copyKey, params: row.params ? { ...row.params } : undefined }]);
    message.success(`已复制为 ${copyKey}`);
  };

  const commitDrawer = () => {
    const trimmedKey = draft.key.trim();
    if (!trimmedKey) {
      message.error('请填写配置名');
      return;
    }
    if (!draft.model.trim()) {
      message.error('请填写模型 ID');
      return;
    }
    const duplicate = profiles.some((p, idx) => idx !== editingIdx && p.key.trim() === trimmedKey);
    if (duplicate) {
      message.error(`配置名 ${trimmedKey} 已存在`);
      return;
    }
    const parsed = parseParamsJSON(draftParamsText);
    if (!parsed.ok) {
      setDraftParamsErr(parsed.error);
      return;
    }
    const saved: ProfileRow = {
      ...draft,
      key: trimmedKey,
      model: draft.model.trim(),
      params: parsed.value,
    };
    if (editingIdx === null) {
      setProfiles((arr) => [...arr, saved]);
    } else {
      setProfiles((arr) => arr.map((item, idx) => (idx === editingIdx ? saved : item)));
    }
    setActiveKind(saved.kind);
    setDrawerOpen(false);
    message.info('已更新模型配置，请点击右上角「保存配置」生效');
  };

  const optionsForKind = (kind: ModelKind, includeVisionLLM = false) =>
    profiles
      .filter((p) => p.key.trim() && (p.kind === kind || (includeVisionLLM && p.kind === 'llm' && (p.input_modalities?.length ? p.input_modalities.includes('image') : p.supports_vision ?? true))))
      .map((p) => ({ value: p.key, label: `${p.key} (${p.provider} / ${p.model || '未填模型'})` }));

  const llmOpts = optionsForKind('llm');
  const llmOptionalOpts = [{ value: '', label: '继承全局默认对话模型' }, ...llmOpts];
  const fallbackField = (key: string, label: string) => (
    <Col xs={24} md={12}>
      <Form.Item name={['role_fallback_profiles', key]} label={label}>
        <Select mode="multiple" allowClear options={llmOpts} placeholder="留空时继承备用档位" />
      </Form.Item>
    </Col>
  );
  const visionOpts = [{ value: '', label: '未接入（暂不生效）' }, ...optionsForKind('vision', true)];
  const ocrOpts = [{ value: '', label: '默认使用内置 OCR' }, ...optionsForKind('ocr')];
  const asrOpts = [{ value: '', label: '未配置' }, ...optionsForKind('asr')];
  const embeddingOpts = [{ value: '', label: '未配置（仅词法检索）' }, ...optionsForKind('embedding')];
  const rerankOpts = [{ value: '', label: '未接入（暂不生效）' }, ...optionsForKind('rerank')];

  const addPresetProvider = (presetKey: string) => {
    const preset = PROVIDER_PRESETS.find((p) => p.key === presetKey);
    const baseKey = preset?.key ?? 'custom_provider';
    let key = baseKey;
    let number = 1;
    while (providers.some((p) => p.key === key) || data?.llm.providers[key]) {
      number += 1;
      key = `${baseKey}_${number}`;
    }
    const existingPreset = providers.some((p) => p.preset === presetKey);
    const name = preset?.name ?? '自定义供应商';
    setProviderEditor({
      index: -1,
      row: {
        key,
        preset: preset?.key ?? '',
        name: number > 1 ? `${name} ${number}` : name,
        base_url: preset?.base_url ?? '',
        api_key_env: existingPreset || number > 1 ? '' : preset?.api_key_env ?? '',
        api_key: '',
        has_api_key: false,
      },
    });
  };

  const saveProviderEditor = () => {
    if (!providerEditor) return;
    const { index, row } = providerEditor;
    const key = row.key.trim();
    if (!key || !row.name.trim()) {
      message.error('请填写连接名称和标识');
      return;
    }
    if (PROVIDER_PRESETS.some((preset) => preset.key === key && preset.key !== row.preset && key !== providers[index]?.key) ||
      (index < 0 && data?.llm.providers[key]) || providers.some((provider, i) => i !== index && provider.key === key)) {
      message.error(`供应商标识 ${key} 已被使用或保留`);
      return;
    }
    try {
      const { protocol } = new URL(row.base_url.trim());
      if (protocol !== 'http:' && protocol !== 'https:') throw new Error();
    } catch {
      message.error('请填写有效的 HTTP 或 HTTPS Base URL');
      return;
    }
    const saved = { ...row, key };
    setProviders((current) => index < 0 ? [...current, saved] : current.map((provider, i) => i === index ? saved : provider));
    setProviderEditor(null);
  };

  const indexedProfiles = profiles
    .map((row, idx) => ({ row, idx }))
    .filter(({ row }) => row.kind === activeKind);

  const currentKindMeta = MODEL_KIND_META.find((m) => m.kind === activeKind)!;

  if (isLoading) return <Card loading />;

  return (
    <>
      <PageHead
        title="系统设置"
        description="模型、账号、接入与运行参数。保存后写入数据目录的 system_config.yaml，重启后仍然生效。"
        extra={
          <>
            <LDAPSettingsButton />
            <Popconfirm title="确定将系统配置恢复为默认值吗？" onConfirm={() => resetMut.mutate()}>
              <Button icon={<ReloadOutlined />} loading={resetMut.isPending}>
                恢复默认
              </Button>
            </Popconfirm>
            <Button type="primary" icon={<SaveOutlined />} loading={saveMut.isPending} onClick={handleSave}>
              保存配置
            </Button>
          </>
        }
      />
      <Form form={form} layout="vertical">
        <Tabs
          tabPosition={tabPosition}
          className="niuma-settings-tabs"
          items={[
            {
              key: 'basic',
              label: '基础设置',
              className: 'niuma-settings-pane',
              children: (
                <Space direction="vertical" size={8} style={{ width: '100%' }}>
                  <Typography.Title level={5} style={{ marginTop: 0 }}>
                    对外地址
                  </Typography.Title>
                  <Form.Item
                    name={['server', 'public_base_url']}
                    label="对外地址"
                    extra={`不填时使用本机地址（当前为 ${data?.server?.default_public_base_url || 'http://127.0.0.1:18487'}）。正式部署必须填写外部能访问的根地址，例如 https://niuma.example.com。不要带路径。用于 IM 回调、机器人消息和通知里的工单链接。保存后持久化，重启后优先于配置文件和环境变量 NIUMA_PUBLIC_BASE_URL。`}
                    rules={[
                      {
                        validator: async (_, value: string) => {
                          const raw = (value ?? '').trim();
                          if (!raw) return;
                          let url: URL;
                          try {
                            url = new URL(raw);
                          } catch {
                            throw new Error('须是 http 或 https 根地址');
                          }
                          if (url.protocol !== 'http:' && url.protocol !== 'https:') {
                            throw new Error('须是 http 或 https 根地址');
                          }
                          if (url.username || url.password || url.search || url.hash || (url.pathname !== '/' && url.pathname !== '')) {
                            throw new Error('不能带账号、路径、参数或锚点');
                          }
                        },
                      },
                    ]}
                  >
                    <Input placeholder={data?.server?.default_public_base_url || 'http://127.0.0.1:18487'} allowClear />
                  </Form.Item>
                  <Typography.Title level={5}>数据保留</Typography.Title>
                  <Row gutter={16}>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item
                        name={['retention', 'agent_events_days']}
                        label="历史数据保留天数"
                        extra="超过保留期后每天自动清理：运行明细（模型请求、工具调用记录，运行记录本身保留）、工单的沙箱工作区、工单附件中除图片以外的文件（清理后在页面上标记为已过期）。已关闭工单的沙箱工作区在关闭后即删除。"
                      >
                        <InputNumber min={7} max={3650} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item
                        name={['retention', 'ticket_pool_idle_days']}
                        label="工单池无更新移除天数"
                        extra="超过设定天数没有更新内容的工单会自动从「工单处理 Agent」池中移除（不关闭工单）；已关闭或已解决的工单也会自动过滤。"
                      >
                        <InputNumber min={1} max={365} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                  </Row>
                </Space>
              ),
            },
            {
              key: 'llm',
              label: '模型配置',
              forceRender: true,
              className: 'niuma-settings-pane niuma-settings-pane--wide',
              children: (
                <Space direction="vertical" size={16} style={{ width: '100%' }}>
                  <Card
                    size="small"
                    title="模型供应商"
                    extra={
                      <Dropdown
                        menu={{
                          items: [
                            ...PROVIDER_PRESETS.map((p) => ({
                              key: p.key,
                              label: p.name,
                              onClick: () => addPresetProvider(p.key),
                            })),
                            { type: 'divider' },
                            {
                              key: 'custom',
                              label: '自定义 OpenAI 兼容供应商',
                              onClick: () => addPresetProvider('custom'),
                            },
                          ],
                        }}
                      >
                        <Button size="small" icon={<PlusOutlined />}>
                          添加供应商
                        </Button>
                      </Dropdown>
                    }
                  >
                    <Table
                      size="small"
                      pagination={false}
                      tableLayout="fixed"
                      scroll={{ x: 620 }}
                      rowKey="key"
                      dataSource={providers}
                      columns={[
                        {
                          title: '连接',
                          width: 240,
                          render: (_, row) => (
                            <Space direction="vertical" size={2}>
                              <Typography.Text strong ellipsis={{ tooltip: row.name }} style={{ maxWidth: 220 }}>{row.name || row.key}</Typography.Text>
                              <Typography.Text type="secondary">{providerPreset(row)?.name ?? '自定义'} · {row.key}</Typography.Text>
                            </Space>
                          ),
                        },
                        {
                          title: 'Base URL',
                          render: (_, row) => (
                            <Typography.Text ellipsis={{ tooltip: row.base_url }} style={{ maxWidth: '100%' }}>{row.base_url || '未填写'}</Typography.Text>
                          ),
                        },
                        {
                          title: '凭证',
                          width: 128,
                          render: (_, row) => row.api_key.trim()
                            ? <Tag color="blue">待保存</Tag>
                            : row.has_api_key ? <Tag color="green">已配置</Tag>
                              : row.api_key_env ? <Tag>环境变量</Tag> : <Typography.Text type="secondary">未配置</Typography.Text>,
                        },
                        {
                          title: '操作',
                          width: 104,
                          fixed: 'right',
                          render: (_, row, index) => (
                            <Space size={4}>
                              <Button size="small" type="text" aria-label={`编辑 ${row.name || row.key}`} icon={<EditOutlined />} onClick={() => setProviderEditor({ index, row })} />
                              <Popconfirm title={`移除连接 ${row.name || row.key}？`} onConfirm={() => setProviders((arr) => arr.filter((_, i) => i !== index))}>
                                <Button size="small" type="text" danger aria-label={`移除 ${row.name || row.key}`} icon={<DeleteOutlined />} />
                              </Popconfirm>
                            </Space>
                          ),
                        },
                      ]}
                    />
                  </Card>

                  <Card
                    size="small"
                    title="模型定义（按类型分开管理）"
                    extra={
                      <Button size="small" type="primary" icon={<PlusOutlined />} onClick={() => openAddDrawer(activeKind)}>
                        添加{currentKindMeta.label}
                      </Button>
                    }
                  >
                    <Space direction="vertical" size={12} style={{ width: '100%' }}>
                      <div style={{ overflowX: 'auto', maxWidth: '100%' }}>
                        <Segmented
                          value={activeKind}
                          onChange={(val) => setActiveKind(val as ModelKind)}
                          options={MODEL_KIND_META.map((m) => ({
                            value: m.kind,
                            label: `${m.label} (${profiles.filter((p) => p.kind === m.kind).length})`,
                          }))}
                        />
                      </div>
                      <Typography.Text type="secondary">{currentKindMeta.hint}</Typography.Text>

                      <Table
                        size="small"
                        pagination={false}
                        tableLayout="fixed"
                        scroll={{ x: 900 }}
                        locale={{ emptyText: `暂未配置${currentKindMeta.label}` }}
                        rowKey={(item) => String(item.idx)}
                        dataSource={indexedProfiles}
                        columns={[
                          {
                            title: '配置名',
                            width: 140,
                            render: (_, { row }) => (
                              <Typography.Text strong ellipsis={{ tooltip: row.key }} style={{ maxWidth: '100%' }}>
                                {row.key}
                              </Typography.Text>
                            ),
                          },
                          {
                            title: '供应商',
                            width: 170,
                            render: (_, { row }) => {
                              const pr = providers.find((p) => p.key === row.provider);
                              const name = pr?.name;
                              const label = name ? `${name} (${row.provider})` : row.provider;
                              return (
                                <Typography.Text ellipsis={{ tooltip: label }} style={{ maxWidth: '100%' }}>
                                  {label}
                                </Typography.Text>
                              );
                            },
                          },
                          {
                            title: '模型 ID',
                            render: (_, { row }) => {
                              const model = row.model || '-';
                              return (
                                <Typography.Text code ellipsis={{ tooltip: model }} style={{ maxWidth: '100%' }}>
                                  {model}
                                </Typography.Text>
                              );
                            },
                          },
                          {
                            title: '规格与请求参数',
                            width: 230,
                            render: (_, { row }) => {
                              const paramCount = row.params ? Object.keys(row.params).length : 0;
                              return (
                                <Space wrap size={4}>
                                  {row.kind === 'llm' && row.max_context ? <Tag>{Math.round(row.max_context / 1000)}k 上下文</Tag> : null}
                                  {row.kind === 'llm' && INPUT_MODALITIES.filter(({ value }) => row.input_modalities?.includes(value))
                                    .map(({ value, label }) => <Tag key={value} color="blue">{label}</Tag>)}
                                  {row.kind === 'embedding' && row.dims ? <Tag>{row.dims} 维</Tag> : null}
                                  {paramCount > 0 ? (
                                    <Tag color="geekblue">自定义参数 {paramCount} 项</Tag>
                                  ) : (
                                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>默认参数</Typography.Text>
                                  )}
                                </Space>
                              );
                            },
                          },
                          {
                            title: '操作',
                            width: 216,
                            fixed: 'right',
                            render: (_, { row, idx }) => (
                              <Space size={4}>
                                <Button
                                  size="small"
                                  icon={<ApiOutlined />}
                                  loading={testingRowIdx === idx}
                                  onClick={() => handleRowTest(row, idx)}
                                >
                                  测试
                                </Button>
                                <Button size="small" icon={<EditOutlined />} onClick={() => openEditDrawer(row, idx)}>
                                  编辑
                                </Button>
                                <Button size="small" icon={<CopyOutlined />} onClick={() => duplicateProfile(row)} />
                                <Popconfirm
                                  title={`确定删除模型配置 ${row.key} 吗？`}
                                  onConfirm={() => setProfiles((arr) => arr.filter((_, i) => i !== idx))}
                                >
                                  <Button size="small" danger type="text" icon={<DeleteOutlined />} />
                                </Popconfirm>
                              </Space>
                            ),
                          },
                        ]}
                      />
                    </Space>
                  </Card>

                  <Card size="small" title="Agent 模型">
                    <Row gutter={16}>
                      <Col xs={24} md={12}>
                        <Form.Item name="llm_default" label="全局默认主模型">
                          <Select options={llmOpts} placeholder="请选择主对话模型" />
                        </Form.Item>
                      </Col>
                      <Col xs={24} md={12}>
                        <Form.Item name="default_fallback_profiles" label="全局通用备用模型">
                          <Select mode="multiple" allowClear options={llmOpts} placeholder="按尝试顺序选择备用档位" />
                        </Form.Item>
                      </Col>
                    </Row>
                    <Tabs
                      size="small"
                      items={[
                        { key: 'dispatcher', label: '调度 Agent', scenes: ['duty_chat', 'ticket_symptom', 'ticket_public_finding'] },
                        { key: 'dws_correlation', label: 'DWS 消息关联' },
                        { key: 'ticket', label: '工单 Agent' },
                        { key: 'curator', label: '总结 Agent', scenes: ['recurring_ticket_review'] },
                        { key: 'memory_reflect', label: '记忆反思' },
                        { key: 'kb_migrator', label: '知识库迁移' },
                      ].map(({ key, label, scenes = [] }) => ({
                        key,
                        label,
                        forceRender: true,
                        children: (
                          <Row gutter={16}>
                            <Col xs={24} md={12}>
                              <Form.Item name={`role_${key}`} label="主模型">
                                <Select options={key === 'kb_migrator' ? [{ value: '', label: '沿用总结 Agent 的模型' }, ...llmOpts] : llmOptionalOpts} />
                              </Form.Item>
                            </Col>
                            {fallbackField(key, '备用模型')}
                            {scenes.length > 0 && (
                              <Col span={24}>
                                <Typography.Title level={5}>场景模型</Typography.Title>
                                {scenes.map((scene) => (
                                  <Row key={scene} gutter={16}>
                                    {scene === 'duty_chat' && (
                                      <Col xs={24} md={12}>
                                        <Form.Item name="role_duty_chat" label="机器人对话主模型">
                                          <Select options={[{ value: '', label: '沿用调度 Agent 的模型' }, ...llmOpts]} />
                                        </Form.Item>
                                      </Col>
                                    )}
                                    {fallbackField(scene, `${CHAT_SCENARIOS.find(({ key }) => key === scene)?.label}备用模型`)}
                                  </Row>
                                ))}
                              </Col>
                            )}
                          </Row>
                        ),
                      }))}
                    />
                  </Card>

                  <Card size="small" title="能力模型">
                    <Row gutter={16} style={{ marginTop: 8 }}>
                      <Col xs={24} sm={12} md={8}>
                        <Form.Item name="role_vision" label="视觉理解" extra="独立视觉档位暂未接入。工单 Agent 按对话模型的输入模态处理图片。">
                          <Select options={visionOpts} />
                        </Form.Item>
                      </Col>
                      <Col xs={24} sm={12} md={8}>
                        <Form.Item name="role_ocr" label="OCR 识别" extra="对话模型未声明支持图片时使用。留空时使用内置离线 OCR。">
                          <Select options={ocrOpts} />
                        </Form.Item>
                      </Col>
                      <Col xs={24} sm={12} md={8}>
                        <Form.Item name="role_asr" label="语音转写" extra="对话模型未声明支持音频时使用。">
                          <Select options={asrOpts} />
                        </Form.Item>
                      </Col>
                      <Col xs={24} sm={12} md={8}>
                        <Form.Item
                          name="role_embedding"
                          label="全局向量嵌入"
                          extra="知识库检索始终为词法检索；仅用于附图相似检索，索引尚未写入。更换模型将使已有向量索引失效"
                        >
                          <Select options={embeddingOpts} />
                        </Form.Item>
                      </Col>
                      <Col xs={24} sm={12} md={8}>
                        <Form.Item name="role_rerank" label="检索重排" extra="当前版本未接入">
                          <Select options={rerankOpts} />
                        </Form.Item>
                      </Col>
                    </Row>
                  </Card>

                </Space>
              ),
            },
            {
              key: 'usage',
              label: '模型用量',
              children: (
                <ModelUsagePanel
                  showRoles
                  periods
                  footnote="总量包含调度、工单、知识整理、记忆反思和知识库迁移。工单页只统计工单 Agent。向量嵌入、语音转写和 OCR 未计入。更早的运行只补记 Token，没有调用次数。"
                />
              ),
            },
            {
              key: 'accounts',
              label: '账号管理',
              children: <AccountsPanel />,
            },
            {
              key: 'runtime',
              label: '执行与运行',
              className: 'niuma-settings-pane',
              children: (
                <Space direction="vertical" size={16} style={{ width: '100%' }}>
                  <Typography.Title level={5} style={{ marginTop: 0 }}>
                    执行沙箱
                  </Typography.Title>
                  <Row gutter={16}>
                    <Col xs={24} md={12}>
                      <Form.Item name={['sandbox', 'default_image']} label="默认执行镜像">
                        <Input />
                      </Form.Item>
                    </Col>
                    <Col xs={24} md={12}>
                      <Form.Item name={['sandbox', 'run_as']} label="运行身份 (UID:GID)">
                        <Input />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} lg={6}>
                      <Form.Item name={['sandbox', 'default_cpu']} label="CPU 核数">
                        <InputNumber min={1} max={16} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} lg={6}>
                      <Form.Item name={['sandbox', 'default_memory_mb']} label="内存上限 (MB)">
                        <InputNumber min={512} max={32768} step={512} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} lg={6}>
                      <Form.Item name={['sandbox', 'default_pids_limit']} label="进程数上限">
                        <InputNumber min={64} max={4096} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} lg={6}>
                      <Form.Item name={['sandbox', 'bash_default_timeout_sec']} label="命令默认超时 (秒)">
                        <InputNumber min={10} max={600} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} lg={6}>
                      <Form.Item name={['sandbox', 'bash_max_timeout_sec']} label="命令最大超时 (秒)">
                        <InputNumber min={60} max={1800} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} lg={6}>
                      <Form.Item name={['sandbox', 'max_global_concurrent_agents']} label="最大并发工单 Agent">
                        <InputNumber min={1} max={50} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                  </Row>
                  <Button icon={<SafetyCertificateOutlined />} loading={checkMut.isPending} onClick={() => checkMut.mutate()}>
                    检查沙箱环境
                  </Button>
                  {checkReport && (
                    <Alert
                      type={checkReport.error ? 'warning' : 'success'}
                      showIcon
                      icon={checkReport.error ? <CloseCircleOutlined /> : <CheckCircleOutlined />}
                      message={checkReport.error ? `环境检查未通过：${checkReport.error}` : '沙箱环境可用'}
                      description={
                        <Descriptions size="small" column={2} style={{ marginTop: 8 }}>
                          <Descriptions.Item label="Docker">
                            {checkReport.docker_ok ? <Tag color="green">可用</Tag> : <Tag color="red">不可用</Tag>}
                          </Descriptions.Item>
                          <Descriptions.Item label="本地镜像">
                            {checkReport.image_exists ? <Tag color="green">已就绪</Tag> : <Tag color="orange">未就绪</Tag>}
                          </Descriptions.Item>
                          {Object.entries(checkReport.tools ?? {}).map(([k, v]) => (
                            <Descriptions.Item key={k} label={k}>
                              <code>{v}</code>
                            </Descriptions.Item>
                          ))}
                        </Descriptions>
                      }
                    />
                  )}
                  <Typography.Title level={5}>运行与上下文</Typography.Title>
                  <Form.Item
                    name={['harness', 'simulate_pi']}
                    label="模拟 PI Agent 调用"
                    valuePropName="checked"
                    extra="默认关闭。开启后，新的 Agent 运行使用 PI 风格的系统提示词和工具清单，可能增加输入 Token。"
                  >
                    <Switch />
                  </Form.Item>
                  <Row gutter={16}>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item name={['harness', 'compaction_trigger_ratio']} label="上下文压缩触发比例">
                        <InputNumber min={0.4} max={0.9} step={0.05} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item name={['harness', 'compaction_keep_recent_tokens']} label="压缩保留最近 Token 数">
                        <InputNumber min={4000} max={64000} step={2000} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item
                        name={['harness', 'max_inline_output_kb']}
                        label="工具输出内联上限 (KB)"
                        extra="超出后完整输出转存到工作区，正文只保留首尾摘要。"
                      >
                        <InputNumber min={4} max={128} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item
                        name={['harness', 'max_inline_output_lines']}
                        label="工具输出内联上限 (行)"
                        extra="与 KB 上限任一超出即触发转存。"
                      >
                        <InputNumber min={50} max={5000} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item name={['harness', 'llm_retry_max']} label="每个模型的最大尝试次数" extra="包含首次调用。临时故障按上限重试，确认欠费、额度耗尽或无权限时直接尝试备用档位。">
                        <InputNumber min={1} max={10} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item name={['harness', 'llm_timeout_sec']} label="单次模型调用超时 (秒)">
                        <InputNumber min={15} max={600} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item
                        name={['harness', 'log_llm_call_details']}
                        label="记录模型调用详情"
                        valuePropName="checked"
                        extra="将对话模型每次调用的脱敏请求和响应写入服务器 JSONL 文件。"
                      >
                        <Switch />
                      </Form.Item>
                    </Col>
                  </Row>
                </Space>
              ),
            },
            {
              key: 'access',
              label: '接入与通知',
              className: 'niuma-settings-pane',
              children: (
                <Space direction="vertical" size={12} style={{ width: '100%' }}>
                  <Typography.Title level={5} style={{ marginTop: 0 }}>
                    IM 与附件
                  </Typography.Title>
                  <Row gutter={16}>
                  <Col xs={24} sm={12} md={8}>
                    <Form.Item name={['channel', 'repo_fetch_interval_minutes']} label="代码库同步间隔 (分钟)">
                      <InputNumber min={1} max={120} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col xs={24} sm={12} md={8}>
                    <Form.Item name={['channel', 'max_archive_extract_mb']} label="压缩包最大解压体积 (MB)">
                      <InputNumber min={64} max={4096} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col xs={24} sm={12} md={8}>
                    <Form.Item name={['channel', 'max_archive_extract_files']} label="压缩包最大文件数">
                      <InputNumber min={100} max={50000} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col xs={24} sm={12} md={8}>
                    <Form.Item name={['channel', 'max_archive_compression_ratio']} label="压缩包最大压缩比">
                      <InputNumber min={10} max={500} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col xs={24} md={12}>
                    <Form.Item
                      name={['channel', 'dingtalk_poll_interval_sec']}
                      label="dws 全局拉取间隔（秒）"
                      extra="所有项目启用的钉钉群统一轮询。每轮结束后等待此间隔。"
                      rules={[{ required: true, type: 'integer', min: 10, max: 300, message: '请输入 10 到 300 秒的整数' }]}
                    >
                      <InputNumber min={10} max={300} precision={0} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={24}>
                    <Form.Item
                      name={['channel', 'dws_config_dir']}
                      label="dws 助理账号配置目录"
                      extra="默认为 <data_dir>/dws。凭证使用钉钉 CLI 的凭证库，需由具有写入权限的后端进程完成授权。"
                    >
                      <Input placeholder="./data/dws" allowClear />
                    </Form.Item>
                  </Col>
                  <Col span={24}>
                    <DwsAuthPanel configDir={watchedDwsConfigDir} />
                  </Col>
                  </Row>
                  <Typography.Title level={5}>通知与邮件</Typography.Title>
                  <Row gutter={16}>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item name={['notify', 'smtp_host']} label="SMTP 服务器">
                        <Input placeholder="smtp.exmail.qq.com" />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={4}>
                      <Form.Item name={['notify', 'smtp_port']} label="SMTP 端口">
                        <InputNumber min={1} max={65535} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} lg={6}>
                      <Form.Item name={['notify', 'smtp_username']} label="SMTP 用户名">
                        <Input />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} lg={6}>
                      <Form.Item
                        name={['notify', 'smtp_password']}
                        label="SMTP 密码"
                        extra={data?.notify.has_smtp_password ? '已配置，留空保留。' : undefined}
                      >
                        <Input.Password autoComplete="new-password" disabled={clearSMTPPassword} />
                      </Form.Item>
                      {data?.notify.has_smtp_password && (
                        <Form.Item label="清除 SMTP 密码">
                          <Switch aria-label="清除 SMTP 密码" checked={clearSMTPPassword} onChange={setClearSMTPPassword} />
                        </Form.Item>
                      )}
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item name={['notify', 'smtp_from']} label="发件人地址">
                        <Input placeholder="niuma@corp.com" />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item name={['notify', 'default_dedupe_minutes']} label="通知去重窗口 (分钟)">
                        <InputNumber min={1} max={120} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} sm={12} md={8}>
                      <Form.Item
                        name={['notify', 'default_tech_assist_timeout_minutes']}
                        label="新建项目默认：技术协助超时 (分钟)"
                        extra="仅创建项目时作为初始值，已有项目在项目设置里各自维护。"
                      >
                        <InputNumber min={5} max={480} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col xs={24} md={12}>
                      <Form.Item name={['notify', 'default_tech_assist_on_timeout']} label="新建项目默认：技术协助超时策略">
                        <Select
                          options={[
                            { value: 'remind_only', label: '仅发送催办提醒（推荐）' },
                            { value: 'escalate', label: '自动转人工处理' },
                          ]}
                        />
                      </Form.Item>
                    </Col>
                  </Row>
                </Space>
              ),
            },
          ]}
        />
      </Form>

      <Modal
        title={providerEditor && providerEditor.index < 0 ? '添加供应商连接' : '编辑供应商连接'}
        open={providerEditor !== null}
        onCancel={() => setProviderEditor(null)}
        onOk={saveProviderEditor}
        okText="应用"
      >
        {providerEditor && (
          <Form layout="vertical" component={false}>
            <Typography.Paragraph type="secondary">
              {providerPreset(providerEditor.row)?.name ?? '自定义 OpenAI 兼容供应商'}
            </Typography.Paragraph>
            <Form.Item label="连接名称" htmlFor="provider-name">
              <Input id="provider-name" value={providerEditor.row.name} onChange={(e) => setProviderEditor({ ...providerEditor, row: { ...providerEditor.row, name: e.target.value } })} />
            </Form.Item>
            <Form.Item label="连接标识" htmlFor="provider-key">
              <Input id="provider-key" readOnly={providerEditor.index >= 0} value={providerEditor.row.key} onChange={(e) => setProviderEditor({ ...providerEditor, row: { ...providerEditor.row, key: e.target.value } })} />
            </Form.Item>
            <Form.Item label="Base URL" htmlFor="provider-url">
              <Input id="provider-url" value={providerEditor.row.base_url} onChange={(e) => setProviderEditor({ ...providerEditor, row: { ...providerEditor.row, base_url: e.target.value } })} />
            </Form.Item>
            <Form.Item label="API Key 环境变量" htmlFor="provider-env">
              <Input id="provider-env" value={providerEditor.row.api_key_env} onChange={(e) => setProviderEditor({ ...providerEditor, row: { ...providerEditor.row, api_key_env: e.target.value } })} />
            </Form.Item>
            <Form.Item label="API Key" htmlFor="provider-key-secret">
              <Input.Password
                id="provider-key-secret"
                autoComplete="new-password"
                value={providerEditor.row.api_key}
                placeholder={providerEditor.row.has_api_key ? '留空保留已配置的 Key' : '可留空并使用环境变量'}
                onChange={(e) => setProviderEditor({ ...providerEditor, row: { ...providerEditor.row, api_key: e.target.value } })}
              />
            </Form.Item>
          </Form>
        )}
      </Modal>

      <Drawer
        title={editingIdx === null ? '添加模型配置' : `编辑模型配置 · ${draft.key}`}
        open={drawerOpen}
        width={580}
        onClose={() => setDrawerOpen(false)}
        footer={
          <Row justify="space-between" align="middle">
            <Col>
              <Button icon={<ApiOutlined />} loading={drawerTestMut.isPending} onClick={() => drawerTestMut.mutate()}>
                测试连通性
              </Button>
            </Col>
            <Col>
              <Space>
                <Button onClick={() => setDrawerOpen(false)}>取消</Button>
                <Button type="primary" onClick={commitDrawer}>
                  确定
                </Button>
              </Space>
            </Col>
          </Row>
        }
      >
        <Space direction="vertical" size={16} style={{ width: '100%' }}>
          <Row gutter={12}>
            <Col xs={24} md={12}>
              <div style={{ marginBottom: 4 }}>配置名</div>
              <Input
                value={draft.key}
                placeholder="例如 deepseek_reasoner"
                onChange={(e) => setDraft((d) => ({ ...d, key: e.target.value }))}
              />
            </Col>
            <Col xs={24} md={12}>
              <div style={{ marginBottom: 4 }}>模型类型</div>
              <Select
                style={{ width: '100%' }}
                value={draft.kind}
                options={MODEL_KIND_META.map((m) => ({ value: m.kind, label: m.label }))}
                onChange={(kind) =>
                  setDraft((d) => ({
                    ...d,
                    kind,
                    max_context: kind === 'llm' ? d.max_context || 128000 : undefined,
                    input_modalities: kind === 'llm' ? d.input_modalities : undefined,
                    dims: kind === 'embedding' ? d.dims || 1024 : undefined,
                  }))
                }
              />
            </Col>
          </Row>

          <Row gutter={12}>
            <Col xs={24} md={12}>
              <div style={{ marginBottom: 4 }}>供应商</div>
              <Select
                style={{ width: '100%' }}
                value={draft.provider}
                options={providers.map((pr) => {
                  const name = pr.name;
                  return { value: pr.key, label: name ? `${name} (${pr.key})` : pr.key };
                })}
                onChange={(provider) => setDraft((d) => ({ ...d, provider, model: '' }))}
              />
            </Col>
            <Col xs={24} md={12}>
              <div style={{ marginBottom: 4 }}>模型 ID</div>
              <AutoComplete
                aria-label="模型 ID"
                style={{ width: '100%' }}
                value={draft.model}
                placeholder="选择预设或输入自定义模型 ID"
                options={(draft.kind === 'llm' ? providers.filter((p) => p.key === draft.provider).flatMap((p) => providerPreset(p)?.models ?? []) : []).map((value) => ({ value }))}
                filterOption={(input, option) => option?.value.toLowerCase().includes(input.toLowerCase()) ?? false}
                onChange={(model) => setDraft((d) => ({ ...d, model }))}
              />
            </Col>
          </Row>

          {draft.kind === 'llm' && (
            <div>
              <div style={{ marginBottom: 4 }}>默认备用档位</div>
              <Select
                aria-label="默认备用档位"
                mode="multiple"
                allowClear
                style={{ width: '100%' }}
                value={draft.fallback ?? []}
                options={[
                  ...llmOpts.filter(({ value }) => value !== draft.key && value !== profiles[editingIdx ?? -1]?.key),
                  ...(draft.fallback ?? []).filter((value) => !llmOpts.some((p) => p.value === value)).map((value) => ({ value, label: value })),
                ]}
                placeholder="按尝试顺序选择备用档位"
                onChange={(fallback) => setDraft((d) => ({ ...d, fallback }))}
              />
            </div>
          )}

          {draft.kind === 'llm' && (
            <Row gutter={12} align="middle">
              <Col xs={24} md={12}>
                <div style={{ marginBottom: 4 }}>上下文窗口 (Tokens)</div>
                <InputNumber
                  style={{ width: '100%' }}
                  min={4096}
                  step={8192}
                  value={draft.max_context ?? 128000}
                  onChange={(val) => setDraft((d) => ({ ...d, max_context: Number(val) || 128000 }))}
                />
              </Col>
              <Col xs={24} md={12}>
                <div style={{ marginBottom: 4 }}>输入模态</div>
                <Select
                  aria-label="输入模态"
                  mode="multiple"
                  style={{ width: '100%' }}
                  placeholder="仅文本"
                  value={draft.input_modalities ?? []}
                  options={INPUT_MODALITIES}
                  onChange={(input_modalities) => setDraft((d) => ({ ...d, input_modalities }))}
                />
                <Typography.Text type="secondary">工单 Agent 会把所选模态的附件直接发给模型供应商。</Typography.Text>
              </Col>
            </Row>
          )}

          {draft.kind === 'embedding' && (
            <Row gutter={12}>
              <Col xs={24} md={12}>
                <div style={{ marginBottom: 4 }}>向量维度 (dims)</div>
                <InputNumber
                  style={{ width: '100%' }}
                  min={64}
                  max={8192}
                  step={128}
                  value={draft.dims ?? 1024}
                  onChange={(val) => setDraft((d) => ({ ...d, dims: Number(val) || 1024 }))}
                />
              </Col>
            </Row>
          )}

          {draft.kind === 'llm' && (
            <div>
              <Typography.Text id="thinking-replay-label">思考内容回传</Typography.Text>
              <Select<ThinkingReplay>
                aria-labelledby="thinking-replay-label"
                style={{ width: '100%', marginTop: 4 }}
                value={draft.thinking_replay ?? 'auto'}
                options={[
                  { value: 'auto', label: '自动（按供应商与模型）' },
                  { value: 'off', label: '关闭回传' },
                  { value: 'tool_calls', label: '仅回传带工具调用的消息' },
                  { value: 'all', label: '回传所有历史思考内容' },
                ]}
                onChange={(thinking_replay) => setDraft((d) => ({ ...d, thinking_replay }))}
              />
              <Typography.Text type="secondary">控制历史思考内容的回传范围。思考开关和强度在下方请求参数中设置。</Typography.Text>
            </div>
          )}

          <div>
            <Row justify="space-between" align="middle" style={{ marginBottom: 6 }}>
              <Col>
                <Typography.Text strong>请求参数 (OpenAI 接口 JSON)</Typography.Text>
              </Col>
              <Col>
                <Dropdown
                  menu={{
                    items: [
                      ...PARAM_PRESETS.map((preset) => ({
                        key: preset.key,
                        label: preset.label,
                        onClick: () => {
                          setDraftParamsText(JSON.stringify(preset.value, null, 2));
                          setDraftParamsErr(null);
                        },
                      })),
                      { type: 'divider' },
                      {
                        key: 'clear',
                        label: '清空为默认 {}',
                        onClick: () => {
                          setDraftParamsText('{}');
                          setDraftParamsErr(null);
                        },
                      },
                    ],
                  }}
                >
                  <Button size="small" icon={<ThunderboltOutlined />}>
                    插入常用模板
                  </Button>
                </Dropdown>
              </Col>
            </Row>
            <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginBottom: 8 }}>
              已识别的 DeepSeek、MiMo、GLM、Kimi、百炼 Qwen 和 OpenAI GPT-5 官方端点默认使用推荐思考参数。此处的显式参数优先。自建端点可插入对应模板。
            </Typography.Paragraph>
            <CodeEditor
              language="json"
              minHeight={200}
              value={draftParamsText}
              onChange={(val) => {
                setDraftParamsText(val);
                const check = parseParamsJSON(val);
                setDraftParamsErr(check.ok ? null : check.error);
              }}
            />
            {draftParamsErr && (
              <Alert type="error" showIcon message={draftParamsErr} style={{ marginTop: 8 }} />
            )}
          </div>

          {drawerTestRes && (
            <Alert
              type={drawerTestRes.ok ? 'success' : 'error'}
              showIcon
              message={
                drawerTestRes.ok
                  ? `连通成功（${drawerTestRes.latency_ms}ms）`
                  : `连通失败（${drawerTestRes.latency_ms}ms）`
              }
              description={drawerTestRes.ok ? drawerTestRes.message || drawerTestRes.model : drawerTestRes.error}
            />
          )}
        </Space>
      </Drawer>
    </>
  );
}
