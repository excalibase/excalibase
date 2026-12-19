import { Link } from 'react-router-dom';

// Shown for a URL no page serves, signed in or out, so the page is not blank. Same look as ProjectNotFoundPage.
export function NotFoundPage() {
  return (
    <section className="mx-auto flex max-w-xl flex-col gap-2 p-6 text-[13px]">
      <h1 className="text-lg font-semibold">Page not found</h1>
      <p className="text-text-secondary">This page does not exist.</p>
      <Link className="btn self-start" to="/">Back to home</Link>
    </section>
  );
}
