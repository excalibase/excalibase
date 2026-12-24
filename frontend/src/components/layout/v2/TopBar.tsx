import { useEffect, useRef, useState, type ReactNode } from 'react';
import { GuardedLink } from '../../services/v2/GuardedLink';
import { mayLeave } from '../../../stores/held-secret';
import { CircleHelp, LifeBuoy, LogOut, MessageCircleQuestion, Moon, Search, Sun, KeyRound, UserRound } from 'lucide-react';
import { DOCS_URL } from './navV2';
import { useAuthStore } from '../../../stores/auth-store';
import { useDarkMode } from '../../../hooks/useDarkMode';
import { useHelpBotOffered, useSupportEmail } from '../../../hooks/useDeploymentMode';
import { HELP_ASSISTANT_LABEL, HelpAssistant } from '../../help/HelpAssistant';

const ICON_BUTTON = 'p-2 rounded-lg text-text-secondary hover:text-text-primary hover:bg-surface-hover min-w-10 min-h-10 inline-flex items-center justify-center';

// A popup that closes on an outside click or Escape.
export function usePopup() {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const outside = (e: MouseEvent) => { if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false); };
    const escape = (e: KeyboardEvent) => { if (e.key === 'Escape') setOpen(false); };
    document.addEventListener('mousedown', outside);
    document.addEventListener('keydown', escape);
    return () => { document.removeEventListener('mousedown', outside); document.removeEventListener('keydown', escape); };
  }, [open]);
  return { open, setOpen, ref };
}

// No notifications API exists yet, so the top bar has no bell; it returns with the API.
// On the admin host there are no customer pages to search or open: no search box, and an account menu of sign-out and theme only.
export function TopBar({ left, onSearch }: { readonly left?: ReactNode; readonly onSearch?: () => void }) {
  const [helpOpen, setHelpOpen] = useState(false);
  const helpOffered = useHelpBotOffered() && onSearch !== undefined;
  return (
    <header className="flex flex-wrap items-center gap-3 px-4 py-2 bg-surface-card border-b border-border-primary flex-shrink-0 max-md:flex-nowrap max-md:gap-2 max-md:px-3">
      <GuardedLink to="/" className="flex items-center gap-2 font-bold text-text-primary" aria-label="Excalibase home">
        <img src="/logo-icon.png" alt="" className="w-6 h-6 object-contain" />
        <span className="max-md:sr-only">Excalibase</span>
      </GuardedLink>
      {left}
      {onSearch ? <button type="button" onClick={onSearch} aria-label="Search"
        className="flex min-w-0 flex-1 basis-64 max-w-xl items-center gap-2 rounded-lg border border-border-primary bg-bg-secondary px-3 min-h-9 text-left text-sm text-text-tertiary hover:bg-surface-hover max-md:ml-auto max-md:min-h-10 max-md:min-w-10 max-md:flex-none max-md:basis-auto max-md:justify-center max-md:px-0">
        <Search className="w-4 h-4" aria-hidden="true" />
        <span className="flex-1 truncate max-md:hidden">Search projects, services, settings and docs</span>
        <kbd className="rounded border border-border-primary px-1.5 text-[11px] max-md:hidden">⌘K</kbd>
      </button> : <span className="flex-1" />}
      <div className="ml-auto flex items-center gap-1 max-md:ml-0 max-md:flex-shrink-0">
        {helpOffered && <button type="button" aria-label={HELP_ASSISTANT_LABEL} title={HELP_ASSISTANT_LABEL} onClick={() => setHelpOpen(true)}
          className={`${ICON_BUTTON} max-md:!hidden`}>
          <MessageCircleQuestion className="w-[18px] h-[18px]" aria-hidden="true" />
        </button>}
        <a href={DOCS_URL} target="_blank" rel="noreferrer" aria-label="Help and docs" className={`${ICON_BUTTON} max-md:!hidden`}>
          <CircleHelp className="w-[18px] h-[18px]" aria-hidden="true" />
        </a>
        <AccountMenu customerPages={onSearch !== undefined} onAskHelp={helpOffered ? () => setHelpOpen(true) : undefined} />
      </div>
      {helpOffered && <HelpAssistant open={helpOpen} onClose={() => setHelpOpen(false)} />}
    </header>
  );
}

// The signed-in person as a round initial; an icon until the name is known.
function Initial({ name }: { readonly name?: string }) {
  const letter = name?.trim().charAt(0).toUpperCase();
  return (
    <span data-testid="account-initial" aria-hidden="true" className="inline-flex w-8 h-8 items-center justify-center rounded-full bg-purple-600 text-sm font-semibold text-white">
      {letter || <UserRound className="w-4 h-4" />}
    </span>
  );
}

export function AccountMenu({ customerPages, onAskHelp }: { readonly customerPages: boolean; readonly onAskHelp?: () => void }) {
  const { open, setOpen, ref } = usePopup();
  const { user, logout } = useAuthStore();
  const { dark, toggle } = useDarkMode();
  const supportEmail = useSupportEmail();
  const item = 'flex w-full items-center gap-2 rounded-lg px-3 py-2 text-sm text-text-secondary hover:bg-surface-hover hover:text-text-primary';
  const line = <hr className="my-1 border-border-primary" />;
  return (
    <div ref={ref} className="relative">
      <button type="button" aria-label="Account menu" aria-haspopup="menu" aria-expanded={open} onClick={() => setOpen(!open)}
        className="inline-flex items-center justify-center rounded-full min-h-9 min-w-9 max-md:min-h-10 max-md:min-w-10">
        <Initial name={user?.username} />
        <span className="sr-only">{user?.username ?? 'Account'}</span>
      </button>
      {open && (
        <div role="menu" className="absolute right-0 top-full z-30 mt-1 w-64 rounded-xl border border-border-primary bg-surface-card p-1 shadow-lg">
          {user && <div data-testid="account-who" className="px-3 py-2">
            <p className="m-0 truncate text-sm font-medium text-text-primary" title={user.username}>{user.username}</p>
            {user.email && <p className="m-0 truncate text-xs text-text-tertiary" title={user.email}>{user.email}</p>}
          </div>}
          {user && line}
          {customerPages && <GuardedLink role="menuitem" to="/account" onClick={() => setOpen(false)} className={item}><UserRound className="w-4 h-4" /> Account</GuardedLink>}
          {customerPages && <GuardedLink role="menuitem" to="/account/tokens" onClick={() => setOpen(false)} className={item}><KeyRound className="w-4 h-4" /> Access keys</GuardedLink>}
          {/* The bar has no room for the help icon on a phone, so it is here. */}
          <a role="menuitem" href={DOCS_URL} target="_blank" rel="noreferrer" className={`${item} md:hidden`}><CircleHelp className="w-4 h-4" /> Help and docs</a>
          {onAskHelp && <button role="menuitem" type="button" onClick={() => { setOpen(false); onAskHelp(); }} className={`${item} md:hidden`}>
            <MessageCircleQuestion className="w-4 h-4" /> {HELP_ASSISTANT_LABEL}</button>}
          {customerPages && supportEmail && <a role="menuitem" href={`mailto:${supportEmail}`} className={item}><LifeBuoy className="w-4 h-4" /> Contact support</a>}
          <button role="menuitem" type="button" onClick={toggle} className={item}>
            {dark ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />} {dark ? 'Light theme' : 'Dark theme'}
          </button>
          {line}
          <button role="menuitem" type="button" onClick={() => { if (mayLeave()) void logout(); }} className={item}><LogOut className="w-4 h-4" /> Sign out</button>
        </div>
      )}
    </div>
  );
}
