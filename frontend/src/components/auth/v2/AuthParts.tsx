import type { ButtonHTMLAttributes, ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { cn } from '../../../utils/cn';

// The class of a text field on an auth page.
export const AUTH_INPUT = 'w-full min-h-[42px] rounded-lg border border-border-secondary bg-bg-tertiary px-3 py-2.5 text-sm text-text-primary placeholder:text-text-tertiary';

export const AUTH_LABEL = 'font-medium text-text-primary';

interface AuthHeadingProps {
  readonly title: string;
  readonly subtitle?: ReactNode;
  readonly step?: string;
}

// The title of an auth card: the page's h1.
export function AuthHeading({ title, subtitle, step }: AuthHeadingProps) {
  return (
    <div>
      {step && <div className="text-xs font-medium uppercase tracking-wide text-text-tertiary">{step}</div>}
      <h1 className="m-0 text-[22px] font-semibold tracking-tight text-text-primary">{title}</h1>
      {subtitle && <p className="mt-1 text-text-tertiary">{subtitle}</p>}
    </div>
  );
}

// A refusal or failure, announced to assistive technology.
export function AuthAlert({ children, testId }: { readonly children: ReactNode; readonly testId?: string }) {
  return (
    <div role="alert" data-testid={testId} className="rounded-lg border border-bad-border bg-bad-surface px-3 py-2.5 text-[13px] text-bad-text">
      {children}
    </div>
  );
}

// A note that is not a failure.
export function AuthNotice({ children, testId }: { readonly children: ReactNode; readonly testId?: string }) {
  return (
    <div data-testid={testId} className="rounded-lg border border-warn-border bg-warn-surface px-3 py-2.5 text-[13px] text-warn-text">
      {children}
    </div>
  );
}

export function AuthLink({ to, children }: { readonly to: string; readonly children: ReactNode }) {
  return <Link to={to} className="text-purple-400 hover:text-purple-300 transition-colors">{children}</Link>;
}

interface AuthButtonProps extends Omit<ButtonHTMLAttributes<HTMLButtonElement>, 'children'> {
  readonly busy?: boolean;
  readonly label: string;
  readonly busyLabel?: string;
  readonly secondary?: boolean;
  readonly danger?: boolean;
}

const BUTTON_CLASS = {
  danger: 'dng',
  secondary: 'border border-border-secondary bg-bg-tertiary text-text-primary',
  primary: 'border-0 bg-purple-600 font-semibold text-white',
} as const;

function buttonVariant({ danger, secondary }: { readonly danger?: boolean; readonly secondary?: boolean }): keyof typeof BUTTON_CLASS {
  if (danger) return 'danger';
  return secondary ? 'secondary' : 'primary';
}

// The full-width action of an auth card, with a spinner while its request is out.
export function AuthButton({ busy, label, busyLabel, secondary, danger, className, ...props }: AuthButtonProps) {
  const spinner = busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />;
  const text = busy && busyLabel ? busyLabel : label;
  return (
    <button {...props} className={cn('flex min-h-[42px] w-full cursor-pointer items-center justify-center gap-2 rounded-lg px-3.5 py-2.5 text-sm disabled:cursor-not-allowed disabled:opacity-50',
      BUTTON_CLASS[buttonVariant({ danger, secondary })], className)}>
      {spinner}{text}
    </button>
  );
}

// "or use your email": the line between the providers and the form.
export function AuthDivider({ children }: { readonly children: ReactNode }) {
  return (
    <div className="flex items-center gap-2.5 text-xs text-text-tertiary before:h-px before:flex-1 before:bg-border-primary before:content-[''] after:h-px after:flex-1 after:bg-border-primary after:content-['']">
      {children}
    </div>
  );
}
