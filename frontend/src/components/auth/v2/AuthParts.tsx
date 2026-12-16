import type { ButtonHTMLAttributes, ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { cn } from '../../../utils/cn';
import { Button } from '../../Button';
import { useAuthV2 } from './AuthLook';

export const V2_INPUT = 'w-full min-h-[42px] rounded-lg border border-border-secondary bg-bg-tertiary px-3 py-2.5 text-sm text-text-primary placeholder:text-text-tertiary';
const V1_INPUT = 'w-full px-3 py-2.5 bg-bg-secondary border border-border-primary rounded-lg text-text-primary placeholder:text-text-tertiary focus:outline-none focus:ring-2 focus:ring-purple-500 focus:border-transparent transition-colors';

// The class of a text field on an auth page.
export function useAuthInput(): string {
  return useAuthV2() ? V2_INPUT : V1_INPUT;
}

export function useAuthLabel(): string {
  return useAuthV2() ? 'font-medium text-text-primary' : 'block text-sm font-medium text-text-secondary mb-1.5';
}

interface AuthHeadingProps {
  readonly title: string;
  readonly subtitle?: ReactNode;
  readonly step?: string;
}

// The title of an auth card: the page's h1 in the console layout, the h2 it was before.
export function AuthHeading({ title, subtitle, step }: AuthHeadingProps) {
  if (!useAuthV2()) {
    return (
      <div>
        <h2 className="text-lg font-semibold text-text-primary mb-1">{title}</h2>
        {subtitle && <p className="text-sm text-text-secondary">{subtitle}</p>}
      </div>
    );
  }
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
  const v2 = useAuthV2();
  return (
    <div role="alert" data-testid={testId} className={v2
      ? 'rounded-lg border border-bad-border bg-bad-surface px-3 py-2.5 text-[13px] text-bad-text'
      : 'px-4 py-3 rounded-lg bg-red-500/10 border border-red-500/30 text-red-400 text-sm'}>
      {children}
    </div>
  );
}

// A note that is not a failure.
export function AuthNotice({ children, testId }: { readonly children: ReactNode; readonly testId?: string }) {
  const v2 = useAuthV2();
  return (
    <div data-testid={testId} className={v2
      ? 'rounded-lg border border-warn-border bg-warn-surface px-3 py-2.5 text-[13px] text-warn-text'
      : 'space-y-3 px-4 py-3 rounded-lg bg-amber-500/10 border border-amber-500/30 text-sm text-amber-300'}>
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

const V2_BUTTON = {
  danger: 'dng',
  secondary: 'border border-border-secondary bg-bg-tertiary text-text-primary',
  primary: 'border-0 bg-purple-600 font-semibold text-white',
} as const;

function buttonVariant({ danger, secondary }: { readonly danger?: boolean; readonly secondary?: boolean }): keyof typeof V2_BUTTON {
  if (danger) return 'danger';
  return secondary ? 'secondary' : 'primary';
}

// The full-width action of an auth card, with a spinner while its request is out.
export function AuthButton({ busy, label, busyLabel, secondary, danger, className, ...props }: AuthButtonProps) {
  const spinner = busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />;
  const text = busy && busyLabel ? busyLabel : label;
  if (!useAuthV2()) {
    return <Button {...props} variant={buttonVariant({ danger, secondary })} className={cn('w-full flex items-center justify-center gap-2', className)}>{spinner}{text}</Button>;
  }
  return (
    <button {...props} className={cn('flex min-h-[42px] w-full cursor-pointer items-center justify-center gap-2 rounded-lg px-3.5 py-2.5 text-sm disabled:cursor-not-allowed disabled:opacity-50',
      V2_BUTTON[buttonVariant({ danger, secondary })], className)}>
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
