import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import './index.css';
import App from './App.tsx';
import { AppToaster } from './components/ui/AppToaster';
import { installChunkErrorReload } from './utils/reloadOnChunkError';
import { reloadWouldLoseWork, setWritingProbe, watchTyping } from './utils/reloadSafety';
import { inBackgroundLoad } from './utils/lazyPart';


// Default to dark mode
document.documentElement.classList.add('dark');

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 60 * 1000,
      refetchOnWindowFocus: false,
      retry: 1,
    },
  },
});

// A stale page asking for a renamed chunk reloads once to pick up the current build, but never
// over an upload or typed text, nor for a file that was only being fetched in the background.
watchTyping();
setWritingProbe(() => queryClient.isMutating() > 0);
installChunkErrorReload({ mustNotReload: () => inBackgroundLoad() || reloadWouldLoseWork() });

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <App />
        <AppToaster />
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>
);
