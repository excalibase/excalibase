import { createContext, useContext } from 'react';

// How many levels a section heading moves up. Studio v2 pages have an h1 above cards written for v1's h3 to h5,
// so they raise those headings by a fixed amount instead of skipping levels; v1 pages shift by nothing.
const HeadingShift = createContext(0);

export function HeadingShiftProvider({ by, children }: { readonly by: number; readonly children: React.ReactNode }) {
  return <HeadingShift.Provider value={by}>{children}</HeadingShift.Provider>;
}

type Level = 2 | 3 | 4 | 5 | 6;
type HeadingProps = React.HTMLAttributes<HTMLHeadingElement> & { readonly level: Level };

// A heading at the level the page's shift allows, never above h2 (the page's own title is the h1).
export function Heading({ level, ...rest }: HeadingProps) {
  const shifted = Math.max(2, level - useContext(HeadingShift)) as Level;
  const Tag = `h${shifted}` as const;
  return <Tag {...rest} />;
}
