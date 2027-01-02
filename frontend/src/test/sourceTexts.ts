import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

const SRC = join(process.cwd(), 'src');

// Comments are for us, not for a customer, so a word or a link in one is never judged.
export const withoutComments = (text: string) => text.replace(/(^|[\s{(])\/\*[\s\S]*?\*\//gm, '$1').replace(/(^|\s)\/\/.*$/gm, '$1');

// Every product file of Studio without its comments.
export function sourceTexts(): { file: string; text: string }[] {
  return (readdirSync(SRC, { recursive: true }) as string[])
    .filter((f) => /\.tsx?$/.test(f) && !/\.test\.tsx?$/.test(f) && !/^test[/\\]/.test(f))
    .map((file) => ({ file, text: withoutComments(readFileSync(join(SRC, file), 'utf8')) }));
}
