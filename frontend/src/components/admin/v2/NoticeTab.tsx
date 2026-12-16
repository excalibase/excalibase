import { LoadingRows } from '../../project/v2/ProjectPage';
import { useState, type FormEvent } from 'react';
import { AdminReadFailed } from '../AdminReadFailed';
import { Button } from '../../Button';
import {
  NOTICE_LEVELS, NOTICE_MAX_TEXT, useAdminNotices, useEndNotice, usePostNotice,
  type AdminNotice, type NoticeDraft, type NoticeLevel,
} from '../../../api/notices';
import { NoticeView, safeNoticeLink } from '../../layout/v2/NoticeView';
import { formatInstant, parseInstant } from '../../../utils/instant';

const FIELD = 'bg-bg-secondary border border-border-primary rounded-lg text-sm text-text-primary px-3 py-2 min-h-10 w-full';
const HOUR_MS = 3_600_000;
const DURATIONS = [
  { hours: 1, label: '1 hour' },
  { hours: 6, label: '6 hours' },
  { hours: 24, label: '1 day' },
  { hours: 72, label: '3 days' },
  { hours: 168, label: '7 days' },
] as const;

const LEVEL_LABEL: Record<NoticeLevel, string> = { info: 'Info', warning: 'Warning', incident: 'Incident' };

// What the server says no to: shown so the admin can fix it, never the raw failure.
function refusal(error: unknown): string {
  const body = (error as { response?: { data?: { error?: string } } } | null)?.response?.data;
  return body?.error ?? 'The notice could not be saved.';
}

function isOpen(notice: AdminNotice, now: number): boolean {
  return parseInstant(notice.endsAt) > now;
}

interface FormState { text: string; level: NoticeLevel; link: string; hours: number }

const EMPTY: FormState = { text: '', level: 'info', link: '', hours: 24 };

// The link is optional, but when given it must be https: checked here so the admin sees why before sending.
export function noticeProblem(form: FormState): string | null {
  if (form.text.trim() === '') return 'Write the notice first.';
  if (form.text.length > NOTICE_MAX_TEXT) return `At most ${NOTICE_MAX_TEXT} characters.`;
  if (form.link.trim() !== '' && !safeNoticeLink(form.link.trim())) return 'The link must be an https address.';
  return null;
}

function toDraft(form: FormState): NoticeDraft {
  const link = form.link.trim();
  return {
    text: form.text.trim(), level: form.level, ...(link ? { link } : {}),
    endsAt: new Date(Date.now() + form.hours * HOUR_MS).toISOString(),
  };
}

function NoticeForm() {
  const [form, setForm] = useState<FormState>(EMPTY);
  const post = usePostNotice();
  const problem = noticeProblem(form);
  const change = <K extends keyof FormState>(key: K, value: FormState[K]) => setForm((prev) => ({ ...prev, [key]: value }));
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (problem) return;
    post.mutate(toDraft(form), { onSuccess: () => setForm(EMPTY) });
  };
  return (
    <form onSubmit={submit} className="space-y-3" aria-label="Post a notice">
      <label className="block text-xs text-text-tertiary">
        <span>Notice</span>
        <textarea className={`mt-1 ${FIELD}`} rows={3} value={form.text} maxLength={NOTICE_MAX_TEXT} onChange={(e) => change('text', e.target.value)}
          placeholder="Stock nginx images crash until release 1.8.1 ships." />
        <span className="mt-1 block text-right tabular-nums">{form.text.length} / {NOTICE_MAX_TEXT}</span>
      </label>
      <div className="grid gap-3 sm:grid-cols-3">
        <label className="block text-xs text-text-tertiary">
          <span>Level</span>
          <select className={`mt-1 ${FIELD}`} value={form.level} onChange={(e) => change('level', e.target.value as NoticeLevel)}>
            {NOTICE_LEVELS.map((level) => <option key={level} value={level}>{LEVEL_LABEL[level]}</option>)}
          </select>
        </label>
        <label className="block text-xs text-text-tertiary">
          <span>Shown for</span>
          <select className={`mt-1 ${FIELD}`} value={form.hours} onChange={(e) => change('hours', Number(e.target.value))}>
            {DURATIONS.map((d) => <option key={d.hours} value={d.hours}>{d.label}</option>)}
          </select>
        </label>
        <label className="block text-xs text-text-tertiary">
          <span>Link (https, optional)</span>
          <input type="url" className={`mt-1 ${FIELD}`} value={form.link} maxLength={500} onChange={(e) => change('link', e.target.value)} placeholder="https://status.example.com" />
        </label>
      </div>
      {form.text.trim() !== '' && (
        <div>
          <p className="mb-1 text-xs text-text-tertiary">Preview</p>
          <div className="overflow-hidden rounded-lg border border-border-primary" data-testid="notice-preview">
            <NoticeView notice={{ text: form.text.trim(), level: form.level, link: form.link.trim() || undefined }} />
          </div>
        </div>
      )}
      {post.isError && <p role="alert" className="text-sm text-bad-text">{refusal(post.error)}</p>}
      <div className="flex items-center gap-3">
        <Button type="submit" disabled={problem !== null || post.isPending}>{post.isPending ? 'Posting…' : 'Post notice'}</Button>
        {problem && form.text !== '' && <span className="text-xs text-text-tertiary">{problem}</span>}
      </div>
      <p className="text-xs text-text-tertiary">Posting replaces the notice now showing. Every post and every end is written to the audit log.</p>
    </form>
  );
}

function OpenNotice({ notice }: { readonly notice: AdminNotice }) {
  const end = useEndNotice();
  return (
    <div className="space-y-2" data-testid="open-notice">
      <p className="text-xs text-text-tertiary">Showing now, until {formatInstant(notice.endsAt)}</p>
      <div className="overflow-hidden rounded-lg border border-border-primary"><NoticeView notice={notice} /></div>
      {end.isError && <p role="alert" className="text-sm text-bad-text">{refusal(end.error)}</p>}
      <Button variant="secondary" disabled={end.isPending} onClick={() => end.mutate(notice.id)}>{end.isPending ? 'Ending…' : 'End notice'}</Button>
    </div>
  );
}

// The Studio notice banner: post a short notice for every signed-in developer, preview it, end it.
export function NoticeTab() {
  const { data, isLoading, isError, error, refetch } = useAdminNotices();
  const now = Date.now();
  const open = data?.find((notice) => isOpen(notice, now) && parseInstant(notice.startsAt) <= now);
  const past = (data ?? []).filter((notice) => notice !== open).slice(0, 5);
  return (
    <div className="space-y-6" data-testid="notice-tab">
      <div>
        <h2 className="text-base font-semibold text-text-primary">Notice banner</h2>
        <p className="text-sm text-text-secondary">A short message shown under the top bar to every signed-in developer, such as a known issue, maintenance or an incident.</p>
      </div>
      {isLoading && <LoadingRows label="Loading" />}
      {isError && <AdminReadFailed what="The notices" error={error} onRetry={() => { void refetch(); }} />}
      {open && <OpenNotice notice={open} />}
      {!isLoading && !isError && !open && <p className="text-sm text-text-secondary" data-testid="no-open-notice">No notice is showing.</p>}
      <NoticeForm />
      {past.length > 0 && (
        <section aria-label="Earlier notices">
          <h3 className="mb-2 text-sm font-medium text-text-primary">Earlier</h3>
          <ul className="space-y-1 text-sm text-text-secondary">
            {past.map((notice) => (
              <li key={notice.id}><span className="text-text-tertiary">{formatInstant(notice.createdAt)}</span> · {LEVEL_LABEL[notice.level]} · {notice.text}</li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
