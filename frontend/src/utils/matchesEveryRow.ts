// "Without any checks" ({}) is the only way the editor writes a rule that matches every row (EXC-1140). The engine
// reads an empty _and, an empty object and _nin [] as true, so those are refused at any depth, and so is what comes
// out true by way of _not or a pattern of only %.

type Truth = 'all' | 'none' | 'some';

export const EVERY_ROW_PROBLEM = 'This rule could match every row, which only "Without any checks" may say. Remove the empty group, condition or list, or choose that.';

class Empty extends Error {}

const both = (parts: Truth[]): Truth => {
  if (parts.includes('none')) return 'none';
  return parts.every((part) => part === 'all') ? 'all' : 'some';
};

const either = (parts: Truth[]): Truth => {
  if (parts.includes('all')) return 'all';
  return parts.every((part) => part === 'none') ? 'none' : 'some';
};

const opposite: Record<Truth, Truth> = { all: 'none', none: 'all', some: 'some' };

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

function operatorTruth(op: string, operand: unknown): Truth {
  const emptyList = Array.isArray(operand) && operand.length === 0;
  if (op === '_nin' && emptyList) throw new Empty();
  if (op === '_in' && emptyList) return 'none';
  const anything = typeof operand === 'string' && /^%+$/.test(operand);
  if (anything && op === '_like') return 'all';
  if (anything && op === '_nlike') return 'none';
  return 'some';
}

function term(key: string, value: unknown): Truth {
  if (key === '_and' || key === '_or') {
    const parts = value as unknown[];
    // An empty _and takes every row; an empty _or takes none.
    if (parts.length === 0 && key === '_and') throw new Empty();
    return (key === '_and' ? both : either)(parts.map(truth));
  }
  if (key === '_not') return opposite[truth(value)];
  if (key === '_exists') {
    // Whether such a row exists is for the data to say; {} there asks for any row of that table.
    const where = (value as { _where: Record<string, unknown> })._where;
    if (Object.keys(where).length > 0) truth(where);
    return 'some';
  }
  const inner = value as Record<string, unknown>;
  const entries = Object.entries(inner);
  // A relationship with nothing asked of it: whether there is a related row at all.
  if (entries.length === 0) return 'some';
  // A relationship: whether a related row matches is for the data to say.
  if (entries.some(([, operand]) => isObject(operand)) || Object.keys(inner).some((op) => op === '_and' || op === '_or')) {
    truth(inner);
    return 'some';
  }
  return both(entries.map(([op, operand]) => operatorTruth(op, operand)));
}

function truth(expression: unknown): Truth {
  const entries = Object.entries(expression as Record<string, unknown>);
  if (entries.length === 0) throw new Empty();
  return both(entries.map(([key, value]) => term(key, value)));
}

// For an expression that already follows the grammar.
export function everyRowProblem(expression: Record<string, unknown>): string | null {
  if (Object.keys(expression).length === 0) return null;
  try {
    return truth(expression) === 'all' ? EVERY_ROW_PROBLEM : null;
  } catch (err) {
    if (err instanceof Empty) return EVERY_ROW_PROBLEM;
    throw err;
  }
}

// JSON.parse rounds a whole number past 2^53 to another one without a word.
export function roundedNumber(text: string): string | null {
  const tokens = /"(?:\\.|[^"\\])*"|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g;
  for (const [token] of text.matchAll(tokens)) {
    const whole = /^-?\d+$/.test(token);
    if (whole && !Number.isSafeInteger(Number(token))) return token;
  }
  return null;
}
