import { Component, Suspense, type ReactNode } from 'react';

// A part fetched when first shown. If its file cannot be fetched (offline, or a deploy renamed it
// after the one automatic reload), or it fails while drawing, this says so instead of the whole page going blank.
class LoadBoundary extends Component<{ readonly children: ReactNode }, { failed: boolean }> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    if (!this.state.failed) return this.props.children;
    return (
      <div role="alert" className="space-y-2 px-5 py-6 text-sm text-text-secondary">
        <p>This part of the page could not be shown. Reload the page to try again.</p>
        <button type="button" onClick={() => window.location.reload()} className="text-accent-primary-hover underline">
          Reload the page
        </button>
      </div>
    );
  }
}

export function LazyPart({ fallback, children }: { readonly fallback: ReactNode; readonly children: ReactNode }) {
  return (
    <LoadBoundary>
      <Suspense fallback={fallback}>{children}</Suspense>
    </LoadBoundary>
  );
}
