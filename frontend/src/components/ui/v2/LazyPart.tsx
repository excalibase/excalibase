import { Component, Suspense, type ReactNode } from 'react';
import { renewFailedParts } from '../../../utils/lazyPart';
import { reloadWouldLoseWork } from '../../../utils/reloadSafety';

const reload = () => {
  if (reloadWouldLoseWork() && !window.confirm('An upload or unsaved text is still open and would be lost. Reload anyway?')) return;
  window.location.reload();
};

interface Props {
  readonly children: ReactNode;
  // A change of this (the address) takes the message away.
  readonly resetKey?: string;
}

// A part fetched when first shown. If its file cannot be fetched (offline, or a deploy renamed it
// and Studio could not reload), or it fails while drawing, this says so instead of the whole page going blank.
class LoadBoundary extends Component<Props, { failed: boolean }> {
  state = { failed: false };

  // A new boundary is a new open: a file that failed with nobody looking is asked for again.
  constructor(props: Props) {
    super(props);
    renewFailedParts();
  }

  static getDerivedStateFromError() {
    return { failed: true };
  }

  componentDidCatch() {
    renewFailedParts();
  }

  componentDidUpdate(before: Props) {
    if (this.state.failed && before.resetKey !== this.props.resetKey) this.setState({ failed: false });
  }

  render() {
    if (!this.state.failed) return this.props.children;
    return (
      <div role="alert" className="space-y-2 px-5 py-6 text-sm text-text-secondary">
        <p>This part of the page could not be shown. Reload the page to try again.</p>
        <button type="button" onClick={reload} className="text-accent-primary-hover underline">
          Reload the page
        </button>
      </div>
    );
  }
}

export function LazyPart({ fallback, children, resetKey }: Props & { readonly fallback: ReactNode }) {
  return (
    <LoadBoundary resetKey={resetKey}>
      <Suspense fallback={fallback}>{children}</Suspense>
    </LoadBoundary>
  );
}
