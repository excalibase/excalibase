import { pageRange } from './dataModel';

const SIZES = [50, 100] as const;

interface TableFooterProps {
  readonly page: number;
  readonly size: number;
  readonly total: number;
  readonly onPage: (page: number) => void;
  readonly onSize: (size: number) => void;
}

export function TableFooter({ page, size, total, onPage, onSize }: TableFooterProps) {
  const last = Math.max(Math.ceil(total / size) - 1, 0);
  return (
    <div className="flex flex-wrap items-center gap-2 border-t border-border-primary px-3.5 py-2 text-xs text-text-tertiary">
      <span>Click a row to edit it in the side panel. Tick rows for bulk actions: the toolbar then shows Export and Delete in place of Sort.</span>
      <span className="ml-auto whitespace-nowrap" data-testid="page-range">{pageRange(page, size, total)}</span>
      <button type="button" className="btn !min-h-7 !px-2 !py-0.5" aria-label="Previous page" disabled={page === 0} onClick={() => onPage(page - 1)}>‹</button>
      <button type="button" className="btn !min-h-7 !px-2 !py-0.5" aria-label="Next page" disabled={page >= last} onClick={() => onPage(page + 1)}>›</button>
      <select className="inp !min-h-7 !px-1.5 !py-0.5" aria-label="Rows per page" value={size} onChange={(event) => onSize(Number(event.target.value))}>
        {SIZES.map((option) => <option key={option} value={option}>{option} / page</option>)}
      </select>
    </div>
  );
}
