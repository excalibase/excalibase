import { Outlet } from 'react-router-dom';
import { Sun, Moon } from 'lucide-react';
import { useDarkMode } from '../../../hooks/useDarkMode';
import { AuthLookProvider } from '../../auth/v2/AuthLook';

// The auth pages of the console layout: the wordmark, then one card (sign in, sign up, reset, verify).
export function AuthLayoutV2() {
  const { dark, toggle } = useDarkMode();
  return (
    <div data-testid="auth-layout-v2" className="relative flex min-h-screen flex-col items-center justify-center gap-5 bg-bg-primary px-4 py-8 text-text-primary">
      <button type="button" onClick={toggle} aria-label={dark ? 'Light theme' : 'Dark theme'}
        className="absolute right-4 top-4 rounded-lg p-2 text-text-secondary hover:bg-surface-hover hover:text-text-primary">
        {dark ? <Sun className="h-5 w-5" aria-hidden="true" /> : <Moon className="h-5 w-5" aria-hidden="true" />}
      </button>
      <div className="flex items-center gap-2 text-xl font-semibold">
        <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="#b9a4ff" strokeWidth="2" aria-hidden="true"><path d="M12 2l9 5v10l-9 5-9-5V7z" /></svg>
        Excalibase
      </div>
      <main className="flex w-full max-w-[400px] flex-col gap-4 rounded-[14px] border border-border-primary bg-surface-card p-7 text-sm">
        <AuthLookProvider value><Outlet /></AuthLookProvider>
      </main>
    </div>
  );
}
