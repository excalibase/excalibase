import { Loader2 } from 'lucide-react';

// The password came back once, to whoever started the database (EXC-1317). Nobody else, and no reload, gets it
// again, so wherever the database is still being built the way to a new one is named.
export function DatabasePasswordNote({ className = '' }: { readonly className?: string }) {
  return (
    <p data-testid="database-password-note" className={`text-sm text-text-secondary ${className}`}>
      The database password is shown once, when the database is created. If you did not save it, an owner or admin can
      use Reset password on the database&apos;s Connect tab once it is ready.
    </p>
  );
}

// A project whose database is being added has none yet, which is not the same as having none.
export function DatabaseBeingAdded({ children }: { readonly children?: React.ReactNode }) {
  return (
    <div data-testid="database-being-added" className="max-w-xl mx-auto py-8 text-center space-y-4">
      <Loader2 className="w-10 h-10 mx-auto text-accent-primary-hover animate-spin" aria-hidden="true" />
      <h2 className="text-lg font-semibold text-text-primary">A database is being added</h2>
      <p className="text-sm text-text-secondary">It can be used once it is ready. This usually takes a few minutes.</p>
      <DatabasePasswordNote />
      {children}
    </div>
  );
}
