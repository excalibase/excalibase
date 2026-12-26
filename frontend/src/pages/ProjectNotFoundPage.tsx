import { Link, useParams } from 'react-router-dom';

// Shown inside the project layout for a project path no page serves, so the page is not blank.
export function ProjectNotFoundPage() {
  const { projectId } = useParams();
  return (
    <section data-testid="not-found-page" className="mx-auto flex max-w-xl flex-col gap-2 p-6 text-[13px]">
      <h1 className="text-lg font-semibold">Page not found</h1>
      <p className="text-text-secondary">This page does not exist in this project.</p>
      <Link className="btn self-start" to={`/project/${projectId}`}>Back to the project</Link>
    </section>
  );
}
