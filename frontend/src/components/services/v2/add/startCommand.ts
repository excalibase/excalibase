export type StartCommand = { readonly args: string[] } | { readonly error: string };

// Words split on spaces; single or double quotes keep a phrase together. Empty means the image's own command.
export function parseStartCommand(text: string): StartCommand {
  const args: string[] = [];
  let word = '';
  let quote = '';
  let inWord = false;
  for (const char of text) {
    if (quote) {
      if (char === quote) quote = '';
      else word += char;
    } else if (char === '"' || char === "'") {
      quote = char;
      inWord = true;
    } else if (/\s/.test(char)) {
      if (inWord) args.push(word);
      word = '';
      inWord = false;
    } else {
      word += char;
      inWord = true;
    }
  }
  if (quote) return { error: 'Close the quote in the start command.' };
  if (inWord) args.push(word);
  return { args };
}

// The words as text that parseStartCommand reads back as the same words.
export function writeStartCommand(args: readonly string[]): string {
  return args.map((arg) => (arg === '' || /[\s'"]/.test(arg) ? `'${arg.replaceAll("'", `'"'"'`)}'` : arg)).join(' ');
}
