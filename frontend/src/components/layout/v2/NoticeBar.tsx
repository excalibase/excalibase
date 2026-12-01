import { useEffect, useState } from 'react';
import { useActiveNotice } from '../../../api/notices';
import { parseInstant } from '../../../utils/instant';
import { NoticeView } from './NoticeView';
import { rememberNoticeDismissed, wasNoticeDismissed } from './noticeStorage';

// setTimeout keeps a 32-bit delay; a longer wait is simply checked again when it fires.
const MAX_WAIT_MS = 2_147_483_647;

// Re-renders once the instant has passed, so the bar hides itself the moment the notice ends
// instead of waiting for the next refresh.
function useExpired(endsAt: string | undefined): boolean {
  const [ticks, setTicks] = useState(0);
  const end = endsAt ? parseInstant(endsAt) : Number.NaN;
  useEffect(() => {
    if (Number.isNaN(end)) return undefined;
    const wait = end - Date.now();
    if (wait <= 0) return undefined;
    const timer = setTimeout(() => setTicks((n) => n + 1), Math.min(wait, MAX_WAIT_MS));
    return () => clearTimeout(timer);
  }, [end]);
  // The tick count only exists to re-render when the timer fires.
  return ticks >= 0 && !Number.isNaN(end) && end <= Date.now();
}

// The notice an admin posted, as a slim bar under the top bar for every signed-in developer.
// A dismissal is remembered per notice id in this browser; a new notice shows again.
export function NoticeBar() {
  const { data: notice } = useActiveNotice();
  const expired = useExpired(notice?.endsAt);
  const [dismissedNow, setDismissedNow] = useState<string | null>(null);
  if (!notice || expired || dismissedNow === notice.id || wasNoticeDismissed(notice.id)) return null;
  const dismiss = () => {
    rememberNoticeDismissed(notice.id);
    setDismissedNow(notice.id);
  };
  return <NoticeView notice={notice} onDismiss={dismiss} />;
}
