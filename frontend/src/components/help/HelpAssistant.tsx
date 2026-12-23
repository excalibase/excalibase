import { useState, type FormEvent } from 'react';
import { useMutation } from '@tanstack/react-query';
import { isAxiosError } from 'axios';
import { askHelp, MAX_QUESTION_LENGTH, type HelpAnswer } from '../../api/help';
import { DOCS_URL } from '../layout/v2/navV2';
import { SidePanel } from '../ui/SidePanel';

export const HELP_ASSISTANT_LABEL = 'Ask the help assistant';

const LINK = 'text-accent-primary underline break-words';

interface Exchange {
  id: number;
  question: string;
  answer: HelpAnswer;
}

// The server answers a refused question with one plain sentence.
function failureText(error: unknown): string {
  const data = isAxiosError(error) ? error.response?.data : undefined;
  return typeof data === 'string' && data.trim() ? data.trim() : 'the help assistant is not available now';
}

const DocsLink = () => <a className={LINK} href={DOCS_URL} target="_blank" rel="noreferrer">Browse the docs</a>;

// The answer is shown as text, never as markup, and only links into our docs are followed.
function Reply({ answer }: { readonly answer: HelpAnswer }) {
  if (!answer.answered) {
    return (
      <p className="text-text-secondary">
        I don't know: the docs I can read do not answer this. <DocsLink />
      </p>
    );
  }
  const pages = answer.sources.filter((s) => s.url.startsWith(`${DOCS_URL}/`));
  return (
    <>
      <p className="whitespace-pre-wrap break-words text-text-primary">{answer.answer}</p>
      {pages.length > 0 && (
        <ul className="mt-2 space-y-1">
          {pages.map((s) => <li key={s.url}><a className={LINK} href={s.url} target="_blank" rel="noreferrer">{s.title}</a></li>)}
        </ul>
      )}
    </>
  );
}

// Questions stay in this panel's memory: nothing is saved, and reloading forgets them.
export function HelpAssistant({ open, onClose }: { readonly open: boolean; readonly onClose: () => void }) {
  const [question, setQuestion] = useState('');
  const [history, setHistory] = useState<Exchange[]>([]);
  const send = useMutation({
    mutationFn: askHelp,
    onSuccess: (answer, asked) => {
      setHistory((past) => [...past, { id: past.length, question: asked, answer }]);
      setQuestion('');
    },
  });
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (question.trim() && !send.isPending) send.mutate(question.trim());
  };

  const form = (
    <form onSubmit={submit} className="space-y-2">
      <label htmlFor="help-question" className="block text-sm font-medium text-text-primary">Your question</label>
      <textarea id="help-question" rows={3} maxLength={MAX_QUESTION_LENGTH} value={question} onChange={(e) => setQuestion(e.target.value)}
        className="w-full rounded-lg border border-border-primary bg-bg-secondary px-3 py-2 text-sm text-text-primary" />
      {send.isError && <p role="alert" className="text-sm text-color-error">{failureText(send.error)} <DocsLink /></p>}
      <button type="submit" disabled={!question.trim() || send.isPending}
        className="rounded-lg bg-accent-primary px-4 min-h-10 text-sm font-medium text-white disabled:opacity-50">
        {send.isPending ? 'Asking…' : 'Ask'}
      </button>
    </form>
  );

  return (
    <SidePanel open={open} onClose={onClose} title="Help assistant" footer={form} width="w-96 max-w-full">
      <p role="note" className="rounded-lg border border-border-primary bg-bg-secondary p-3 text-xs text-text-secondary">
        You are talking to an AI, not a person. Your question is sent to an AI provider. It answers from our
        public docs, cannot see your projects, and can be wrong: check the linked pages. Do not paste passwords,
        keys or customer data.
      </p>
      <div className="mt-4 space-y-4 text-sm" aria-live="polite">
        {history.map((exchange) => (
          <div key={exchange.id} className="space-y-2">
            <p className="font-medium text-text-primary break-words">{exchange.question}</p>
            <Reply answer={exchange.answer} />
          </div>
        ))}
      </div>
    </SidePanel>
  );
}
