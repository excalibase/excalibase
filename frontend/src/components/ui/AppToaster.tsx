import { Toaster } from 'sonner';

const BASE = 'flex w-[356px] items-start gap-2 rounded-lg border px-3 py-2.5 text-[13px] shadow-lg';

// Drawers (SidePanel) open from the right with their actions at the bottom, so
// toasts stack bottom-left where they never cover a drawer's footer. They stay
// 6 s (paused while hovered) and carry a close button; colours are the board's.
export function AppToaster() {
  return (
    <Toaster
      position="bottom-left"
      duration={6000}
      closeButton
      toastOptions={{
        unstyled: true,
        classNames: {
          toast: `${BASE} border-border-secondary bg-surface-card text-text-primary`,
          success: 'border-ok-border bg-ok-surface text-ok-text',
          error: 'border-bad-border bg-bad-surface text-bad-text',
          warning: 'border-warn-border bg-warn-surface text-warn-text',
          closeButton: 'order-last ml-auto text-text-secondary',
        },
      }}
    />
  );
}
