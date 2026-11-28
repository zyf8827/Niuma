import { Space, Typography } from 'antd';
import type { ReactNode } from 'react';

// Heading shared by the top-level pages: title and description on the left, actions on the right.
export function PageHead({ title, description, extra }: { title: string; description?: ReactNode; extra?: ReactNode }) {
  return (
    <div className="mendora-page-head">
      <div style={{ minWidth: 0 }}>
        <Typography.Title level={4} style={{ margin: 0, letterSpacing: '-0.01em' }}>
          {title}
        </Typography.Title>
        {description ? (
          <Typography.Text type="secondary" style={{ fontSize: 13 }}>
            {description}
          </Typography.Text>
        ) : null}
      </div>
      {extra ? <Space wrap>{extra}</Space> : null}
    </div>
  );
}
