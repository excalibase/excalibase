// JSON.parse keeps only the last of two keys with one name, so the first is lost without a word. For an access rule
// that can drop a deny or a condition, so such a text is refused. Call it on text that already parses.
export function duplicateKey(text: string): string | null {
  const tokens = /"(?:\\.|[^"\\])*"(\s*:)?|[{}[\]]/g;
  const open: (Set<string> | null)[] = [];
  for (const [token, colon] of text.matchAll(tokens)) {
    if (token === '{') open.push(new Set());
    else if (token === '[') open.push(null);
    else if (token === '}' || token === ']') open.pop();
    else if (colon !== undefined) {
      const key = JSON.parse(token.slice(0, -colon.length)) as string;
      const seen = open.at(-1);
      if (seen?.has(key)) return key;
      seen?.add(key);
    }
  }
  return null;
}

export const duplicateKeyProblem = (key: string) => `"${key}" is written twice in one object, so one of the two would be lost`;
