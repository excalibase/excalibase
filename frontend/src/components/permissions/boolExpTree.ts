// The part of the permission grammar the Visual tab can show: comparisons joined by _and and _or. _not, _exists
// and relationships stay on the JSON tab. The server stays the judge of what an expression may say.
import { isColumnName, isSessionVariable } from '../../utils/permissionRules';
import type { Parsed } from '../policyEditor/VisualJsonEditor';
import { duplicateKey, duplicateKeyProblem } from '../policyEditor/duplicateKey';

export type Scalar = string | number | boolean;
export type Operand = Scalar | Scalar[];
export type Join = '_and' | '_or';

export interface Rule {
  readonly type: 'rule';
  readonly field: string;
  readonly op: string;
  readonly value: Operand;
}

export interface Group {
  readonly type: 'group';
  readonly join: Join;
  readonly items: readonly Node[];
}

export type Node = Rule | Group;

// Nothing chosen yet, every row ({}), or rules.
export type Tree = { readonly kind: 'none' } | { readonly kind: 'all' } | { readonly kind: 'rules'; readonly root: Group };

export const COLUMN_OPERATORS = ['_eq', '_neq', '_gt', '_gte', '_lt', '_lte', '_in', '_nin', '_like', '_nlike', '_is_null'];
export const SESSION_OPERATORS = ['_eq', '_neq', '_in', '_nin', '_is_null'];
export const LIST_OPERATORS = new Set(['_in', '_nin']);

class Unshowable extends Error {}

const cannot = (what: string): never => {
  throw new Unshowable(`The Visual tab cannot show ${what}. Edit it on the JSON tab.`);
};

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

// A value the form can hold and write back unchanged.
function keeps(value: unknown): value is Scalar {
  if (typeof value === 'number') return Number.isFinite(value) && (!Number.isInteger(value) || Number.isSafeInteger(value));
  return typeof value === 'string' || typeof value === 'boolean';
}

// A list is typed with commas, so its items are of one type and hold no comma or surrounding space.
function keepsList(value: unknown): value is Scalar[] {
  return Array.isArray(value) && value.every((item) => keeps(item) && typeof item === typeof value[0]
    && !(typeof item === 'string' && (item === '' || item !== item.trim() || item.includes(',') || isSessionVariable(item))));
}

function keepsOperand(op: string, value: unknown): value is Operand {
  if (op === '_is_null') return typeof value === 'boolean';
  if (LIST_OPERATORS.has(op)) return keepsList(value) || (typeof value === 'string' && isSessionVariable(value));
  if (op === '_like' || op === '_nlike') return typeof value === 'string';
  return keeps(value);
}

function rulesOf(field: string, comparisons: unknown): Rule[] {
  const session = isSessionVariable(field);
  if (!session && (field.startsWith('_') || !isColumnName(field))) return cannot(`"${field}"`);
  if (!isObject(comparisons) || Object.keys(comparisons).length === 0) return cannot(`"${field}"`);
  const operators = session ? SESSION_OPERATORS : COLUMN_OPERATORS;
  return Object.entries(comparisons).map(([op, value]) => {
    if (!operators.includes(op) || !keepsOperand(op, value)) return cannot(`the comparison on "${field}"`);
    return { type: 'rule', field, op, value };
  });
}

const isJoin = (key: string): key is Join => key === '_and' || key === '_or';

// The nodes of one object: an _and/_or group, or the comparisons it holds, which the server joins with AND.
function nodesOf(value: unknown): Node[] {
  if (!isObject(value)) return cannot('an expression that is not an object');
  return Object.entries(value).flatMap(([key, inner]): Node[] => {
    if (!isJoin(key)) return rulesOf(key, inner);
    if (!Array.isArray(inner)) return cannot(`${key} without a list`);
    // An empty _and matches every row, which a group on screen with nothing in it would not say.
    if (key === '_and' && inner.length === 0) return cannot(`an empty ${key}`);
    return [{ type: 'group', join: key, items: inner.map(nodeOf) }];
  });
}

function nodeOf(value: unknown): Node {
  const nodes = nodesOf(value);
  if (nodes.length === 0) return cannot('an empty object inside a group');
  return nodes.length === 1 ? nodes[0] : { type: 'group', join: '_and', items: nodes };
}

function treeOf(value: unknown): Tree {
  const nodes = nodesOf(value);
  if (nodes.length === 0) return { kind: 'all' };
  const only = nodes.length === 1 ? nodes[0] : null;
  return { kind: 'rules', root: only?.type === 'group' ? only : { type: 'group', join: '_and', items: nodes } };
}

export function parseTree(text: string): Parsed<Tree> {
  if (!text.trim()) return { ok: true, value: { kind: 'none' } };
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return { ok: false, error: 'The expression is not valid JSON' };
  }
  const twice = duplicateKey(text);
  if (twice !== null) return { ok: false, error: duplicateKeyProblem(twice) };
  try {
    return { ok: true, value: treeOf(parsed) };
  } catch (err) {
    if (err instanceof Unshowable) return { ok: false, error: err.message };
    throw err;
  }
}

const written = (node: Node): Record<string, unknown> =>
  node.type === 'rule' ? { [node.field]: { [node.op]: node.value } } : { [node.join]: node.items.map(written) };

export function formatTree(tree: Tree): string {
  if (tree.kind === 'none') return '';
  if (tree.kind === 'all') return '{}';
  const { join, items } = tree.root;
  // An AND of nothing would read as "every row", which only "Without any checks" may say.
  if (join === '_and' && items.length === 0) return '';
  // One comparison under AND is written plainly; a lone group keeps its wrapper so it stays on screen.
  const plain = join === '_and' && items.length === 1 && items[0].type === 'rule';
  return JSON.stringify(written(plain ? items[0] : tree.root), null, 2);
}
