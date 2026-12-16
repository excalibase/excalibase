import { cn } from '../utils/cn';

interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  readonly variant?: 'primary' | 'secondary' | 'danger' | 'ghost';
  readonly size?: 'sm' | 'md' | 'lg';
  readonly children: React.ReactNode;
}

export function Button({
  variant = 'primary',
  size = 'md',
  className,
  children,
  ...props
}: Readonly<ButtonProps>) {
  // A disabled button is dimmed and shows a not-allowed cursor, so it never
  // looks pressable.
  // The disabled rule is the one global one (index.css): 0.5 opacity, not-allowed cursor.
  const variants = {
    primary: 'pri',
    secondary: 'btn',
    danger: 'dng',
    ghost: 'ghost hover:bg-surface-hover',
  };

  const sizes = {
    sm: 'min-h-8 px-3 py-1.5 text-sm',
    md: '',
    lg: 'min-h-11 px-6 text-base',
  };

  return (
    <button
      className={cn(variants[variant], sizes[size], className)}
      {...props}
    >
      {children}
    </button>
  );
}
