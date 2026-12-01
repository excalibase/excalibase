import type { FullConfig } from '@playwright/test';

// Asks the dev server for the app's entry once before the specs start, so Vite has compiled the
// shared modules and the first specs on a busy machine do not pay for it inside their timeouts.
export default async function warmVite(config: FullConfig): Promise<void> {
  const baseURL = config.projects[0]?.use.baseURL;
  if (!baseURL) return;
  for (const path of ['/', '/src/main.tsx']) {
    try {
      await fetch(new URL(path, baseURL), { signal: AbortSignal.timeout(60_000) });
    } catch (err) {
      console.warn(`warm-up of ${path} skipped: ${err instanceof Error ? err.message : String(err)}`);
    }
  }
}
