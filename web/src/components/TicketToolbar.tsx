import { PlusOutlined } from '@ant-design/icons';
import { Button, Checkbox, Input, Select, Space } from 'antd';
import type { CSSProperties } from 'react';

interface TicketToolbarProps {
  // The phone layout: search on its own line, then the two selects side by side.
  compact: boolean;
  query: string;
  onQueryChange: (value: string) => void;
  status: string;
  onStatusChange: (value: string) => void;
  reporter: string;
  onReporterChange: (value: string) => void;
  reporterOptions: { value: string; label: string }[];
  onlyOpen: boolean;
  onOnlyOpenChange: (checked: boolean) => void;
  onCreate: () => void;
}

const statusOptions = [
  { value: 'investigating', label: '排查中' },
  { value: 'waiting_info', label: '待补充' },
  { value: 'waiting_tech_assist', label: '待技术协助' },
  { value: 'confirmed_issue', label: '已确认缺陷' },
  { value: 'answered', label: '已答复' },
  { value: 'escalated', label: '已转人工' },
  { value: 'human_handling', label: '人工处理中' },
  { value: 'closed', label: '已关闭' },
];

// Search and filters above a project's ticket list. The wide layout keeps them on one line; the
// compact one gives the search a row of its own, pairs the two selects, and ends with the
// "open only" box and the create button.
export function TicketToolbar({
  compact,
  query,
  onQueryChange,
  status,
  onStatusChange,
  reporter,
  onReporterChange,
  reporterOptions,
  onlyOpen,
  onOnlyOpenChange,
  onCreate,
}: TicketToolbarProps) {
  const search = (style?: CSSProperties) => (
    <Input.Search
      allowClear
      style={style}
      placeholder="搜索工单编号或标题"
      value={query}
      onChange={(event) => onQueryChange(event.target.value)}
    />
  );
  const statusSelect = (style?: CSSProperties) => (
    <Select
      allowClear
      style={style}
      placeholder="筛选状态"
      value={status || undefined}
      onChange={(value) => onStatusChange(value ?? '')}
      options={statusOptions}
    />
  );
  const reporterSelect = (style?: CSSProperties) => (
    <Select
      allowClear
      showSearch
      style={style}
      placeholder="筛选上报人"
      value={reporter || undefined}
      onChange={(value) => onReporterChange(value ?? '')}
      options={reporterOptions}
    />
  );
  const onlyOpenBox = (
    <Checkbox checked={onlyOpen} onChange={(event) => onOnlyOpenChange(event.target.checked)}>
      只显示打开的工单
    </Checkbox>
  );
  const createButton = (
    <Button type="primary" icon={<PlusOutlined />} onClick={onCreate}>
      新建工单
    </Button>
  );

  if (compact) {
    const fluid = { width: '100%' };
    return (
      <div className="niuma-toolbar niuma-toolbar--compact">
        <div className="niuma-toolbar__search">{search(fluid)}</div>
        {statusSelect(fluid)}
        {reporterSelect(fluid)}
        <div className="niuma-toolbar__end">
          {onlyOpenBox}
          {createButton}
        </div>
      </div>
    );
  }

  return (
    <div className="niuma-toolbar">
      <Space wrap style={{ flex: '1 1 280px' }}>
        {search({ width: '100%', maxWidth: 240 })}
        {statusSelect({ width: 140 })}
        {reporterSelect({ width: 140 })}
        {onlyOpenBox}
      </Space>
      {createButton}
    </div>
  );
}
