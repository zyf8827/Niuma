import {
  CheckCircleOutlined,
  CloseCircleOutlined,
  DeleteOutlined,
  PlusOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  SaveOutlined,
} from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Col,
  Descriptions,
  Form,
  Input,
  InputNumber,
  Popconfirm,
  Row,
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
import { LDAPSettingsButton } from '../components/LDAPSettingsButton';
import type { SandboxCheckReport, SystemConfigPayload } from '../types/domain';

export function SystemSettingsPage() {
  const qc = useQueryClient();
  const { data, isLoading } = useQuery({ queryKey: ['system-config'], queryFn: api.getSystemConfig });
  const [form] = Form.useForm();
  const [checkReport, setCheckReport] = useState<SandboxCheckReport | null>(null);
  const [providers, setProviders] = useState<Array<{ key: string; base_url: string; api_key_env: string }>>([]);
  const [profiles, setProfiles] = useState<Array<{ key: string; provider: string; model: string; max_context: number }>>([]);

  useEffect(() => {
    if (!data) return;
    form.setFieldsValue({
      llm_default: data.llm.default_model_profile,
      role_dispatcher: data.llm.role_default_profiles?.dispatcher ?? '',
      role_ticket: data.llm.role_default_profiles?.ticket ?? '',
      role_curator: data.llm.role_default_profiles?.curator ?? '',
      role_memory_reflect: data.llm.role_default_profiles?.memory_reflect ?? '',
      role_vision: data.llm.role_default_profiles?.vision ?? '',
      role_ocr: data.llm.role_default_profiles?.ocr ?? '',
      role_asr: data.llm.role_default_profiles?.asr ?? '',
      role_embedding: data.llm.role_default_profiles?.embedding ?? '',
      role_rerank: data.llm.role_default_profiles?.rerank ?? '',
      media: data.media,
      sandbox: data.sandbox,
      channel: data.channel,
      harness: data.harness,
      notify: data.notify,
      retention: data.retention,
    });
    setProviders(Object.entries(data.llm.providers ?? {}).map(([key, v]) => ({ key, ...v })));
    setProfiles(
      Object.entries(data.llm.model_profiles ?? {}).map(([key, v]) => ({
        key,
        provider: v.provider,
        model: v.model,
        max_context: v.max_context ?? 128000,
      })),
    );
  }, [data, form]);

  const embeddingProfile = data?.llm.role_default_profiles?.embedding;
  const embeddingProvider = embeddingProfile ? data?.llm.model_profiles[embeddingProfile]?.provider : undefined;

  const saveMut = useMutation({
    mutationFn: async () => {
      const v = await form.validateFields();
      const provMap: SystemConfigPayload['llm']['providers'] = {};
      for (const p of providers) {
        if (p.key.trim()) provMap[p.key.trim()] = { base_url: p.base_url.trim(), api_key_env: p.api_key_env.trim() };
      }
      const profMap: SystemConfigPayload['llm']['model_profiles'] = {};
      for (const p of profiles) {
        if (p.key.trim()) {
          profMap[p.key.trim()] = {
            ...data?.llm.model_profiles[p.key.trim()],
            provider: p.provider.trim(),
            model: p.model.trim(),
            max_context: Number(p.max_context) || 128000,
          };
        }
      }
      return api.updateSystemConfig({
        llm: {
          default_model_profile: v.llm_default,
          role_default_profiles: {
            dispatcher: v.role_dispatcher ?? '',
            ticket: v.role_ticket ?? '',
            curator: v.role_curator ?? '',
            memory_reflect: v.role_memory_reflect ?? '',
            vision: v.role_vision ?? '',
            ocr: v.role_ocr ?? '',
            asr: v.role_asr ?? '',
            embedding: v.role_embedding ?? '',
            rerank: v.role_rerank ?? '',
          },
          providers: provMap,
          model_profiles: profMap,
        },
        media: v.media,
        sandbox: v.sandbox,
        channel: v.channel,
        harness: v.harness,
        notify: v.notify,
        retention: v.retention,
      });
    },
    onSuccess: () => {
      message.success('系统配置已保存并立即生效');
      qc.invalidateQueries({ queryKey: ['system-config'] });
      qc.invalidateQueries({ queryKey: ['system-defaults'] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const resetMut = useMutation({
    mutationFn: api.resetSystemConfig,
    onSuccess: () => {
      message.success('已恢复常规系统配置的推荐默认值');
      qc.invalidateQueries({ queryKey: ['system-config'] });
      qc.invalidateQueries({ queryKey: ['system-defaults'] });
    },
  });

  const checkMut = useMutation({
    mutationFn: () => api.checkSandbox(form.getFieldValue(['sandbox', 'default_image'])),
    onSuccess: (rep) => setCheckReport(rep),
    onError: (e: Error) => message.error(e.message),
  });

  const profileOpts = profiles
    .filter((p) => p.key.trim())
    .map((p) => ({ value: p.key, label: `${p.key} (${p.provider} / ${p.model})` }));
  const optionalProfileOpts = [{ value: '', label: '继承全局统一默认 LLM' }, ...profileOpts];

  if (isLoading) return <Card loading />;

  return (
    <Card
      title="系统配置中心"
      extra={
        <Space>
          <LDAPSettingsButton />
          <Popconfirm title="确定将常规系统配置恢复为推荐默认值吗？" onConfirm={() => resetMut.mutate()}>
            <Button icon={<ReloadOutlined />} loading={resetMut.isPending}>
              恢复推荐默认值
            </Button>
          </Popconfirm>
          <Button type="primary" icon={<SaveOutlined />} loading={saveMut.isPending} onClick={() => saveMut.mutate()}>
            保存全部配置
          </Button>
        </Space>
      }
    >
      <Form form={form} layout="vertical">
        <Tabs
          items={[
            {
              key: 'llm',
              label: 'LLM 供应商与模型',
              children: (
                <Space direction="vertical" size={16} style={{ width: '100%' }}>
                  <Alert
                    type="info"
                    showIcon
                    message="四级继承顺序：Project 角色覆写 > Project 默认 > 系统角色默认 > 系统全局统一默认。任一角色留空即自动继承上一级。"
                  />
                  <Row gutter={16}>
                    <Col span={8}>
                      <Form.Item name="llm_default" label="全局统一默认 LLM" extra="所有未单独指定模型的 Agent 均使用此档位">
                        <Select options={profileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_dispatcher" label="调度 Agent 默认" extra="推荐快速模型，保障 ≤15s 首次响应">
                        <Select options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_ticket" label="工单 Agent 默认" extra="推荐强推理/工具调用稳定模型">
                        <Select options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_curator" label="总结 Agent 默认">
                        <Select options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_memory_reflect" label="记忆反思任务默认">
                        <Select options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_vision" label="视觉理解 (Vision)">
                        <Select options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_ocr" label="高精度 OCR 模型 (OpenAI/vLLM)" extra="如 DeepSeek-OCR / PaddleOCR-VL / Qwen-VL-OCR；留空降级离线 RapidOCR">
                        <Select options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_asr" label="语音转写 (ASR · /v1/audio/transcriptions)" extra="如 Qwen3-ASR / SenseVoice / Whisper">
                        <Select options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_embedding" label="全局向量嵌入模型" extra="更换模型需全量重建向量索引">
                        <Select disabled options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name="role_rerank" label="检索重排 (Rerank)">
                        <Select options={optionalProfileOpts} />
                      </Form.Item>
                    </Col>
                  </Row>

                  <Card
                    size="small"
                    title="OpenAI 兼容供应商"
                    extra={
                      <Button
                        size="small"
                        icon={<PlusOutlined />}
                        onClick={() => setProviders((p) => [...p, { key: 'new_provider', base_url: 'https://', api_key_env: '' }])}
                      >
                        添加供应商
                      </Button>
                    }
                  >
                    <Table
                      size="small"
                      pagination={false}
                      rowKey={(_, i) => String(i)}
                      dataSource={providers}
                      columns={[
                        {
                          title: '标识',
                          width: 150,
                          render: (_, r, i) => (
                            <Input
                              disabled={r.key === embeddingProvider}
                              value={r.key}
                              onChange={(e) => setProviders((arr) => arr.map((x, idx) => (idx === i ? { ...x, key: e.target.value } : x)))}
                            />
                          ),
                        },
                        {
                          title: 'Base URL',
                          render: (_, r, i) => (
                            <Input
                              disabled={r.key === embeddingProvider}
                              value={r.base_url}
                              onChange={(e) => setProviders((arr) => arr.map((x, idx) => (idx === i ? { ...x, base_url: e.target.value } : x)))}
                            />
                          ),
                        },
                        {
                          title: 'API Key 环境变量名',
                          width: 220,
                          render: (_, r, i) => (
                            <Input
                              value={r.api_key_env}
                              onChange={(e) => setProviders((arr) => arr.map((x, idx) => (idx === i ? { ...x, api_key_env: e.target.value } : x)))}
                            />
                          ),
                        },
                        {
                          title: '操作',
                          width: 70,
                          render: (_, r, i) => (
                            <Button
                              disabled={r.key === embeddingProvider}
                              danger
                              type="text"
                              icon={<DeleteOutlined />}
                              onClick={() => setProviders((arr) => arr.filter((_, idx) => idx !== i))}
                            />
                          ),
                        },
                      ]}
                    />
                  </Card>

                  <Card
                    size="small"
                    title="模型档位 (Model Profiles)"
                    extra={
                      <Button
                        size="small"
                        icon={<PlusOutlined />}
                        onClick={() =>
                          setProfiles((p) => [...p, { key: 'custom', provider: providers[0]?.key || 'dashscope', model: '', max_context: 128000 }])
                        }
                      >
                        添加档位
                      </Button>
                    }
                  >
                    <Table
                      size="small"
                      pagination={false}
                      rowKey={(_, i) => String(i)}
                      dataSource={profiles}
                      columns={[
                        {
                          title: '档位名',
                          width: 140,
                          render: (_, r, i) => (
                            <Input
                              disabled={r.key === embeddingProfile}
                              value={r.key}
                              onChange={(e) => setProfiles((arr) => arr.map((x, idx) => (idx === i ? { ...x, key: e.target.value } : x)))}
                            />
                          ),
                        },
                        {
                          title: '供应商',
                          width: 150,
                          render: (_, r, i) => (
                            <Select
                              style={{ width: '100%' }}
                              disabled={r.key === embeddingProfile}
                              value={r.provider}
                              options={providers.map((pr) => ({ value: pr.key, label: pr.key }))}
                              onChange={(val) => setProfiles((arr) => arr.map((x, idx) => (idx === i ? { ...x, provider: val } : x)))}
                            />
                          ),
                        },
                        {
                          title: '模型 ID',
                          render: (_, r, i) => (
                            <Input
                              disabled={r.key === embeddingProfile}
                              value={r.model}
                              onChange={(e) => setProfiles((arr) => arr.map((x, idx) => (idx === i ? { ...x, model: e.target.value } : x)))}
                            />
                          ),
                        },
                        {
                          title: '上下文窗口',
                          width: 140,
                          render: (_, r, i) => (
                            <InputNumber
                              style={{ width: '100%' }}
                              min={4096}
                              step={8192}
                              value={r.max_context}
                              onChange={(val) => setProfiles((arr) => arr.map((x, idx) => (idx === i ? { ...x, max_context: Number(val) || 128000 } : x)))}
                            />
                          ),
                        },
                        {
                          title: '操作',
                          width: 70,
                          render: (_, r, i) => (
                            <Button
                              disabled={r.key === embeddingProfile}
                              danger
                              type="text"
                              icon={<DeleteOutlined />}
                              onClick={() => setProfiles((arr) => arr.filter((_, idx) => idx !== i))}
                            />
                          ),
                        },
                      ]}
                    />
                  </Card>
                </Space>
              ),
            },
            {
              key: 'media',
              label: '多模态与音视频',
              children: (
                <Space direction="vertical" size={16} style={{ width: '100%' }}>
                  <Alert
                    type="info"
                    showIcon
                    message="入库自动轻量预处理（离线 RapidOCR + 轻量 VLM + 场景突变抽帧 + ASR），排查期开放多工具供 Agent 按需深挖；长音频按配置自动截断与分段切片，兼容 vLLM ASR 窗口限制。"
                  />
                  <Row gutter={16}>
                    <Col span={8}>
                      <Form.Item name={['media', 'auto_preprocess_enabled']} label="启用入库自动多模态预处理" valuePropName="checked">
                        <Switch />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name={['media', 'image_vlm_desc_enabled']} label="入库生成图片 VLM 结构化摘要" valuePropName="checked">
                        <Switch />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item name={['media', 'multimodal_embed_enabled']} label="启用工单附图多模态向量索引（以图搜图）" valuePropName="checked">
                        <Switch />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item
                        name={['media', 'audio_max_minutes']}
                        label="长音频最大处理时长 (分钟)"
                        extra="超出此时长自动截断并提示，默认 10 分钟"
                      >
                        <InputNumber min={1} max={120} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item
                        name={['media', 'audio_segment_seconds']}
                        label="音频分段切片时长 (秒)"
                        extra="兼容 vLLM ASR 单请求上限，推荐 180 秒（3 分钟）"
                      >
                        <InputNumber min={30} max={600} step={30} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item
                        name={['media', 'video_scene_threshold']}
                        label="视频场景突变抽帧阈值"
                        extra="ffmpeg scene 阈值，推荐 0.15（越小抽帧越密）"
                      >
                        <InputNumber min={0.05} max={0.8} step={0.05} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item
                        name={['media', 'video_fallback_interval_sec']}
                        label="视频保底抽帧间隔 (秒)"
                        extra="无画面突变时保底间隔，默认 2 秒"
                      >
                        <InputNumber min={1} max={30} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={8}>
                      <Form.Item
                        name={['media', 'video_max_keyframes']}
                        label="单视频入库最大关键帧数"
                        extra="默认 16 帧（Agent 排查期可对可疑时段加密重抽）"
                      >
                        <InputNumber min={4} max={64} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                  </Row>
                </Space>
              ),
            },
            {
              key: 'sandbox',
              label: '执行沙箱',
              children: (
                <Space direction="vertical" size={16} style={{ width: '100%' }}>
                  <Alert
                    type="info"
                    showIcon
                    message="沙箱默认断网、根文件系统只读；每个 Agent 仅在独立 /workspace 可读写，源码与外部文件统一只读挂载至 /readonly/。"
                  />
                  <Row gutter={16}>
                    <Col span={12}>
                      <Form.Item name={['sandbox', 'default_image']} label="默认离线执行镜像" extra="默认 mendora-agent-runtime:3.12（运行时不拉取）">
                        <Input />
                      </Form.Item>
                    </Col>
                    <Col span={12}>
                      <Form.Item name={['sandbox', 'run_as']} label="非 root 运行身份 (UID:GID)" extra="默认 10001:10001">
                        <Input />
                      </Form.Item>
                    </Col>
                    <Col span={6}>
                      <Form.Item name={['sandbox', 'default_cpu']} label="单容器 CPU 核数" extra="推荐 2">
                        <InputNumber min={1} max={16} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={6}>
                      <Form.Item name={['sandbox', 'default_memory_mb']} label="单容器内存 (MB)" extra="推荐 4096 (4GB)">
                        <InputNumber min={512} max={32768} step={512} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={6}>
                      <Form.Item name={['sandbox', 'default_pids_limit']} label="进程数上限 (PIDs)" extra="防 fork 炸弹，推荐 512">
                        <InputNumber min={64} max={4096} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={6}>
                      <Form.Item name={['sandbox', 'workspace_quota_mb']} label="Workspace 配额 (MB)" extra="推荐 5120 (5GB)">
                        <InputNumber min={256} max={51200} step={256} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={6}>
                      <Form.Item name={['sandbox', 'bash_default_timeout_sec']} label="Bash 默认超时 (秒)" extra="推荐 120">
                        <InputNumber min={10} max={600} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={6}>
                      <Form.Item name={['sandbox', 'bash_max_timeout_sec']} label="Bash 最大超时 (秒)" extra="推荐 600">
                        <InputNumber min={60} max={1800} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={6}>
                      <Form.Item name={['sandbox', 'container_keep_days_on_close']} label="关闭后保留天数" extra="便于工单重开，推荐 7 天">
                        <InputNumber min={1} max={90} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                    <Col span={6}>
                      <Form.Item name={['sandbox', 'max_global_concurrent_agents']} label="全局最大并发容器数" extra="推荐 5">
                        <InputNumber min={1} max={50} style={{ width: '100%' }} />
                      </Form.Item>
                    </Col>
                  </Row>
                  <Button icon={<SafetyCertificateOutlined />} loading={checkMut.isPending} onClick={() => checkMut.mutate()}>
                    检查执行环境（验证 Docker、本地镜像与离线工具链）
                  </Button>
                  {checkReport && (
                    <Alert
                      type={checkReport.error ? 'warning' : 'success'}
                      showIcon
                      icon={checkReport.error ? <CloseCircleOutlined /> : <CheckCircleOutlined />}
                      message={checkReport.error ? `环境自检未通过：${checkReport.error}` : '沙箱执行环境自检通过'}
                      description={
                        <Descriptions size="small" column={2} style={{ marginTop: 8 }}>
                          <Descriptions.Item label="Docker">
                            {checkReport.docker_ok ? <Tag color="green">可用</Tag> : <Tag color="red">不可用</Tag>}
                          </Descriptions.Item>
                          <Descriptions.Item label="本地镜像">
                            {checkReport.image_exists ? <Tag color="green">已就绪</Tag> : <Tag color="orange">未构建/未导入</Tag>}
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
                </Space>
              ),
            },
            {
              key: 'channel',
              label: 'IM 接入与附件',
              children: (
                <Row gutter={16}>
                  <Col span={8}>
                    <Form.Item name={['channel', 'dingtalk_poll_interval_sec']} label="钉钉群消息轮询间隔 (秒)" extra="通过 dws 助理账号增量拉取，默认 30 秒">
                      <InputNumber min={10} max={300} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['channel', 'mention_immediate_pull_timeout_sec']} label="@ 触发立即拉取超时 (秒)" extra="保障 ≤15s 首次响应，默认 3 秒">
                      <InputNumber min={1} max={10} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['channel', 'unattributed_retention_days']} label="未归属群消息保留天数" extra="隐私最小化，默认 30 天">
                      <InputNumber min={1} max={365} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['channel', 'bot_disconnect_alert_minutes']} label="机器人断连告警阈值 (分钟)" extra="默认 5 分钟">
                      <InputNumber min={1} max={60} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['channel', 'repo_fetch_interval_minutes']} label="代码库定时 Fetch 间隔 (分钟)" extra="默认 10 分钟">
                      <InputNumber min={1} max={120} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['channel', 'max_archive_extract_mb']} label="压缩包最大解压体积 (MB)" extra="防磁盘打满，推荐 1024 (1GB)">
                      <InputNumber min={64} max={4096} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['channel', 'max_archive_extract_files']} label="压缩包最大文件数" extra="防小文件炸弹，推荐 5000">
                      <InputNumber min={100} max={50000} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['channel', 'max_archive_compression_ratio']} label="压缩包最大压缩比" extra="防 zip bomb，推荐 100">
                      <InputNumber min={10} max={500} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                </Row>
              ),
            },
            {
              key: 'harness',
              label: 'Harness 与压缩',
              children: (
                <Row gutter={16}>
                  <Col span={8}>
                    <Form.Item name={['harness', 'compaction_trigger_ratio']} label="上下文压缩触发比例" extra="超过模型窗口比例时自动压缩，默认 0.70">
                      <InputNumber min={0.4} max={0.9} step={0.05} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['harness', 'compaction_keep_recent_tokens']} label="压缩保留最近 Token 数" extra="对标 pi 默认 20000 tokens">
                      <InputNumber min={4000} max={64000} step={2000} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['harness', 'max_inline_output_kb']} label="工具输出内联上限 (KB)" extra="超出落盘 /workspace/.out/，推荐 32KB">
                      <InputNumber min={8} max={128} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['harness', 'max_inline_output_lines']} label="工具输出内联上限 (行)" extra="推荐 800 行">
                      <InputNumber min={100} max={5000} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['harness', 'tool_retry_max']} label="工具参数错误重试上限" extra="默认 2 次">
                      <InputNumber min={0} max={5} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['harness', 'llm_retry_max']} label="LLM 失败退避重试上限" extra="默认 3 次">
                      <InputNumber min={0} max={10} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['harness', 'llm_timeout_sec']} label="单次 LLM 调用超时 (秒)" extra="默认 120 秒">
                      <InputNumber min={15} max={600} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                </Row>
              ),
            },
            {
              key: 'notify',
              label: '通知与 SMTP',
              children: (
                <Row gutter={16}>
                  <Col span={8}>
                    <Form.Item name={['notify', 'smtp_host']} label="SMTP 服务器">
                      <Input placeholder="smtp.exmail.qq.com" />
                    </Form.Item>
                  </Col>
                  <Col span={4}>
                    <Form.Item name={['notify', 'smtp_port']} label="SMTP 端口">
                      <InputNumber min={1} max={65535} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={6}>
                    <Form.Item name={['notify', 'smtp_username']} label="SMTP 用户名">
                      <Input />
                    </Form.Item>
                  </Col>
                  <Col span={6}>
                    <Form.Item label="SMTP 密码">
                      <Typography.Text type="secondary">通过启动配置文件设置</Typography.Text>
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['notify', 'smtp_from']} label="发件人地址">
                      <Input placeholder="mendora@corp.com" />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['notify', 'default_dedupe_minutes']} label="默认通知去重窗口 (分钟)" extra="同工单同级别不重复告警，默认 10 分钟">
                      <InputNumber min={1} max={120} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['notify', 'default_tech_assist_timeout_minutes']} label="技术协助默认超时 (分钟)" extra="默认 60 分钟">
                      <InputNumber min={5} max={480} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={12}>
                    <Form.Item
                      name={['notify', 'default_tech_assist_on_timeout']}
                      label="技术协助超时默认策略"
                      extra="推荐仅二次提醒（remind_only），避免短暂未看 Web 即误转人工导致 AI 静默"
                    >
                      <Select
                        options={[
                          { value: 'remind_only', label: '仅发送二次催办提醒（推荐，保持 AI 等待）' },
                          { value: 'escalate', label: '自动转为人工接管（AI 立即停止回复）' },
                        ]}
                      />
                    </Form.Item>
                  </Col>
                </Row>
              ),
            },
            {
              key: 'retention',
              label: '数据保留',
              children: (
                <Row gutter={16}>
                  <Col span={8}>
                    <Form.Item name={['retention', 'agent_events_days']} label="Agent 执行明细日志保留天数" extra="摘要长期保留，明细默认 180 天">
                      <InputNumber min={7} max={3650} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={8}>
                    <Form.Item name={['retention', 'audit_logs_days']} label="审计日志保留天数" extra="默认 365 天">
                      <InputNumber min={30} max={3650} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                  <Col span={24}>
                    <Typography.Text type="secondary">
                      说明：工单主体、附件、公共知识库与 Agent 私有记忆 Git 仓库默认长期保留。
                    </Typography.Text>
                  </Col>
                </Row>
              ),
            },
          ]}
        />
      </Form>
    </Card>
  );
}
