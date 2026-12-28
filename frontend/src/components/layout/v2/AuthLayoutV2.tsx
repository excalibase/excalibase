import type { ReactNode } from 'react';
import { Outlet } from 'react-router-dom';
import { Sun, Moon } from 'lucide-react';
import { useDarkMode } from '../../../hooks/useDarkMode';
import { Brand } from '../../brand/Brand';

// The auth pages of the console layout: the wordmark, then one card (sign in, sign up, reset, verify).
export function AuthLayoutV2({ children }: { readonly children?: ReactNode }) {
  const { dark, toggle } = useDarkMode();
  return (
    <div data-testid="auth-layout-v2" className="relative flex min-h-screen flex-col items-center justify-center gap-5 bg-bg-primary px-4 py-8 text-text-primary">
      <button type="button" onClick={toggle} aria-label={dark ? 'Light theme' : 'Dark theme'}
        className="absolute right-4 top-4 rounded-lg p-2 text-text-secondary hover:bg-surface-hover hover:text-text-primary">
        {dark ? <Sun className="h-5 w-5" aria-hidden="true" /> : <Moon className="h-5 w-5" aria-hidden="true" />}
      </button>
      <div className="flex items-center gap-2 text-xl font-semibold">
        <Brand />
      </div>
      <main className="flex w-full max-w-[400px] flex-col gap-4 rounded-[14px] border border-border-primary bg-surface-card p-7 text-sm">
        {children ?? <Outlet />}
      </main>
    </div>
  );
}
