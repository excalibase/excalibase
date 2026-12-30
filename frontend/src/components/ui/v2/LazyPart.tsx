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

// Marks a failure whose address is not noted yet, so a new address in the same step does not clear it.
const JUST_FAILED = Symbol('just failed');

interface State {
  readonly failed: boolean;
  readonly shownFor: string | undefined | typeof JUST_FAILED;
}

// A part fetched when first shown. If its file cannot be fetched (offline, or a deploy renamed it
// and Studio could not reload), or it fails while drawing, this says so instead of the whole page going blank.
class LoadBoundary extends Component<Props, State> {
  state: State = { failed: false, shownFor: this.props.resetKey };

  // A new boundary is a new open: a file that failed with nobody looking is asked for again.
  constructor(props: Props) {
    super(props);
    renewFailedParts();
  }

  static getDerivedStateFromError(): State {
    return { failed: true, shownFor: JUST_FAILED };
  }

  static getDerivedStateFromProps({ resetKey }: Props, { shownFor }: State): State | null {
    return shownFor === resetKey ? null : { failed: shownFor === JUST_FAILED, shownFor: resetKey };
  }

  componentDidCatch() {
    renewFailedParts();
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
