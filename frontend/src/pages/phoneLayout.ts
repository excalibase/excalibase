// Class lists for the pages that fit a phone under the Studio v2 shell. With studio_v2 off every list is what the
// page always used, so the current layout is unchanged.

export interface TablesLayout {
  readonly root: string;
  readonly list: string;
  readonly detail: string;
  readonly header: string;
  readonly toolbar: string;
}

export function tablesLayout(v2: boolean): TablesLayout {
  if (!v2) {
    return {
      root: 'flex gap-4 h-[calc(100vh-220px)]',
      list: 'w-64',
      detail: '',
      header: 'flex items-center justify-between',
      toolbar: 'flex items-center gap-1',
    };
  }
  return {
    root: 'flex flex-col gap-4 md:h-[calc(100vh-220px)] md:flex-row',
    list: 'max-h-60 w-full md:max-h-none md:w-64',
    detail: 'min-h-[50vh] min-w-0 md:min-h-0',
    header: 'flex flex-wrap items-center justify-between gap-2',
    toolbar: 'flex flex-wrap items-center gap-1',
  };
}

export interface TabBarLayout {
  // The element that holds the bar's bottom rule when the bar scrolls; undefined when the bar carries its own rule.
  readonly wrapper: string | undefined;
  readonly bar: string;
  readonly tab: string;
}

// With studio_v2 the bar scrolls sideways on a phone, so its rule sits on a wrapper and the scroller overlaps it by
// 1px (-mb-px), which keeps the active tab's underline on the rule and the page height as it was.
export function tabBarLayout(v2: boolean): TabBarLayout {
  if (!v2) return { wrapper: undefined, bar: 'flex border-b border-border-primary px-4', tab: '-mb-px' };
  return { wrapper: 'border-b border-border-primary', bar: 'flex overflow-x-auto overflow-y-hidden px-4 -mb-px', tab: 'flex-shrink-0' };
}

// A wide table in a bordered box: it scrolls inside the box on a phone instead of being cut off.
export const tableBoxOverflow = (v2: boolean): string => (v2 ? 'overflow-x-auto' : 'overflow-hidden');

// A list beside its detail (collections beside documents): stacked on a phone with studio_v2, as it always was without.
export function splitLayout(v2: boolean): { readonly root: string; readonly side: string } {
  if (!v2) return { root: 'flex gap-6', side: 'w-64' };
  return { root: 'flex flex-col gap-6 md:flex-row', side: 'w-full md:w-64' };
}

// A title with its buttons on one row: the row wraps on a phone with studio_v2, as it never did without.
export const headerRowLayout = (v2: boolean): string =>
  v2 ? 'flex flex-wrap items-center justify-between gap-3' : 'flex items-center justify-between';

// The functions list beside the selected function's detail: stacked on a phone with studio_v2; side by side, as it always was, without.
export function functionsLayout(v2: boolean): { readonly root: string; readonly list: string; readonly detail: string } {
  if (!v2) return { root: 'flex gap-4 h-[calc(100vh-220px)]', list: 'w-72 flex-shrink-0', detail: 'flex-1' };
  return {
    root: 'flex flex-col gap-4 md:h-[calc(100vh-220px)] md:flex-row',
    list: 'max-h-60 w-full md:max-h-none md:w-72 md:flex-shrink-0',
    detail: 'min-h-[50vh] min-w-0 flex-1 md:min-h-0',
  };
}
