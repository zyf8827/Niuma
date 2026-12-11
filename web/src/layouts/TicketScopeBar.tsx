import { ArrowLeftOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Breadcrumb, Button } from 'antd';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { COMPACT_LAYOUT_QUERY, useMediaQuery } from '../utils/useMediaQuery';
import { projectSectionPath } from './projectSections';

// A ticket opened from a DingTalk notification still shows which project it belongs to.
export function TicketScopeBar({ ticketId }: { ticketId: string }) {
  const navigate = useNavigate();
  const location = useLocation();
  const compact = useMediaQuery(COMPACT_LAYOUT_QUERY);
  const { data: ticket } = useQuery({
    queryKey: ['ticket', ticketId],
    queryFn: () => api.getTicket(ticketId),
    enabled: !!ticketId,
  });
  const { data: projectsData } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const project = projectsData?.items.find((p) => p.id === ticket?.project_id);
  const projectPath = ticket?.project_id ? projectSectionPath(ticket.project_id, 'tickets') : undefined;
  const projectLabel = project ? `${project.key} · ${project.name}` : '所属项目';

  const goBack = () => {
    if (location.key !== 'default') {
      navigate(-1);
      return;
    }
    // A deep link has no history to go back to; fall through to the owning project.
    navigate(projectPath ?? '/projects');
  };

  return (
    <div className="niuma-scope">
      <div className="niuma-frame niuma-scope-inner">
        <Button type="text" size="small" className="niuma-scope-back" icon={<ArrowLeftOutlined />} onClick={goBack}>
          返回
        </Button>
        {compact ? (
          // The crumbs end with the ticket's number, which the page title repeats. The project
          // alone fits on the row of the back button, so the bar keeps to that one row.
          projectPath ? (
            <Link className="niuma-scope-crumb" to={projectPath}>
              {projectLabel}
            </Link>
          ) : (
            <span className="niuma-scope-crumb">工单</span>
          )
        ) : (
          <Breadcrumb
            className="niuma-scope-breadcrumb"
            items={
              projectPath
                ? [{ title: <Link to={projectPath}>{projectLabel}</Link> }, { title: '工单' }, ...(ticket?.number ? [{ title: ticket.number }] : [])]
                : [{ title: '工单' }]
            }
          />
        )}
      </div>
    </div>
  );
}
