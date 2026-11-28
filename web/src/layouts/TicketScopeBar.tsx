import { ArrowLeftOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Breadcrumb, Button } from 'antd';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { projectSectionPath } from './projectSections';

// A ticket opened from a DingTalk notification still shows which project it belongs to.
export function TicketScopeBar({ ticketId }: { ticketId: string }) {
  const navigate = useNavigate();
  const location = useLocation();
  const { data: ticket } = useQuery({
    queryKey: ['ticket', ticketId],
    queryFn: () => api.getTicket(ticketId),
    enabled: !!ticketId,
  });
  const { data: projectsData } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const project = projectsData?.items.find((p) => p.id === ticket?.project_id);

  const goBack = () => {
    if (location.key !== 'default') {
      navigate(-1);
      return;
    }
    // A deep link has no history to go back to; fall through to the owning project.
    navigate(ticket?.project_id ? projectSectionPath(ticket.project_id, 'tickets') : '/projects');
  };

  const projectTitle = ticket?.project_id ? (
    <Link to={projectSectionPath(ticket.project_id, 'tickets')}>
      {project ? `${project.key} · ${project.name}` : '所属项目'}
    </Link>
  ) : (
    '工单'
  );

  return (
    <div className="mendora-scope">
      <div className="mendora-frame mendora-scope-inner">
        <Button type="text" size="small" className="mendora-scope-back" icon={<ArrowLeftOutlined />} onClick={goBack}>
          返回
        </Button>
        <Breadcrumb
          className="mendora-scope-breadcrumb"
          items={
            ticket?.project_id
              ? [{ title: projectTitle }, { title: '工单' }, ...(ticket.number ? [{ title: ticket.number }] : [])]
              : [{ title: '工单' }]
          }
        />
      </div>
    </div>
  );
}
