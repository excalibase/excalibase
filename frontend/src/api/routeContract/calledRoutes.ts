// Reads every api.get/post/put/patch/delete call in Studio's source and works
// out the paths it can ask for, for the route contract test (EXC-1159). A part
// only known at run time reads as PARAM.
import ts from 'typescript';

export const PARAM = '{param}';
const METHODS = new Set(['get', 'post', 'put', 'patch', 'delete']);
const MAX_DEPTH = 12;
const MAX_PATHS = 64;

export interface Call {
  method: string;
  path: string;
  where: string;
}

type Bindings = ReadonlyMap<ts.Symbol, string[]>;

// The arguments each function parameter is given, across the program.
type Passed = ReadonlyMap<ts.Symbol, ts.Expression[]>;

interface Context {
  checker: ts.TypeChecker;
  passed: Passed;
  bindings: Bindings;
  depth: number;
}

const join = (heads: string[], tails: string[]) =>
  [...new Set(heads.flatMap((head) => tails.map((tail) => head + tail)))].slice(0, MAX_PATHS);

function symbolOf(node: ts.Node, checker: ts.TypeChecker): ts.Symbol | undefined {
  const symbol = checker.getSymbolAtLocation(node);
  if (!symbol) return undefined;
  const isAlias = (symbol.flags & ts.SymbolFlags.Alias) !== 0;
  return isAlias ? checker.getAliasedSymbol(symbol) : symbol;
}

// The literals a value's type allows, e.g. action: 'reset' | 'enable'.
function literalsOf(node: ts.Expression, checker: ts.TypeChecker): string[] | undefined {
  const type = checker.getTypeAtLocation(node);
  const types = type.isUnion() ? type.types : [type];
  const values = types.map((t) => (t.isStringLiteral() ? t.value : undefined));
  return values.every((v) => v !== undefined) ? (values as string[]) : undefined;
}

function returnsOf(body: ts.ConciseBody): ts.Expression[] {
  if (!ts.isBlock(body)) return [body];
  const found: ts.Expression[] = [];
  const walk = (node: ts.Node) => {
    if (ts.isFunctionLike(node)) return;
    if (ts.isReturnStatement(node) && node.expression) found.push(node.expression);
    ts.forEachChild(node, walk);
  };
  walk(body);
  return found;
}

function functionOf(declaration: ts.Declaration | undefined): ts.FunctionLikeDeclaration | undefined {
  if (!declaration) return undefined;
  if (ts.isFunctionDeclaration(declaration) || ts.isMethodDeclaration(declaration)) return declaration;
  if (ts.isVariableDeclaration(declaration) || ts.isPropertyAssignment(declaration)) {
    const value = declaration.initializer;
    if (value && (ts.isArrowFunction(value) || ts.isFunctionExpression(value))) return value;
  }
  return undefined;
}

function evaluateCall(node: ts.CallExpression, context: Context): string[] {
  const callee = node.expression;
  if (ts.isIdentifier(callee) && callee.text === 'encodeURIComponent') return evaluate(node.arguments[0], context);
  const name = ts.isPropertyAccessExpression(callee) ? callee.name : callee;
  const declaration = functionOf(symbolOf(name, context.checker)?.valueDeclaration);
  if (!declaration?.body) return [PARAM];
  const bindings = new Map(context.bindings);
  declaration.parameters.forEach((parameter, i) => {
    const symbol = context.checker.getSymbolAtLocation(parameter.name);
    const argument = node.arguments[i] ?? parameter.initializer;
    if (symbol && argument) bindings.set(symbol, evaluate(argument, context));
  });
  const inner = { ...context, bindings, depth: context.depth + 1 };
  const paths = returnsOf(declaration.body).flatMap((expression) => evaluate(expression, inner));
  return paths.length ? [...new Set(paths)] : [PARAM];
}

function passedArguments(sources: ts.SourceFile[], checker: ts.TypeChecker): Passed {
  const passed = new Map<ts.Symbol, ts.Expression[]>();
  const walk = (node: ts.Node) => {
    ts.forEachChild(node, walk);
    if (!ts.isCallExpression(node)) return;
    const callee = ts.isPropertyAccessExpression(node.expression) ? node.expression.name : node.expression;
    functionOf(symbolOf(callee, checker)?.valueDeclaration)?.parameters.forEach((parameter, i) => {
      const symbol = checker.getSymbolAtLocation(parameter.name);
      const argument = node.arguments[i];
      if (symbol && argument) passed.set(symbol, [...(passed.get(symbol) ?? []), argument]);
    });
  };
  sources.forEach(walk);
  return passed;
}

function evaluateName(node: ts.Expression, context: Context): string[] {
  const symbol = symbolOf(ts.isPropertyAccessExpression(node) ? node.name : node, context.checker);
  const bound = symbol && context.bindings.get(symbol);
  if (bound && !bound.every((v) => v === PARAM)) return bound;
  const declaration = symbol?.valueDeclaration;
  const passed = symbol && !bound ? context.passed.get(symbol) : undefined;
  if (passed) {
    const inner = { ...context, depth: context.depth + 1 };
    return [...new Set(passed.flatMap((argument) => evaluate(argument, inner)))].slice(0, MAX_PATHS);
  }
  if (declaration && (ts.isVariableDeclaration(declaration) || ts.isPropertyAssignment(declaration)) && declaration.initializer) {
    return evaluate(declaration.initializer, { ...context, depth: context.depth + 1 });
  }
  return literalsOf(node, context.checker) ?? [PARAM];
}

function evaluate(node: ts.Expression | undefined, context: Context): string[] {
  if (!node || context.depth > MAX_DEPTH) return [PARAM];
  if (ts.isStringLiteralLike(node)) return [node.text];
  if (ts.isTemplateExpression(node)) {
    // An id that defaults to '' is still an id where it stands for a whole segment.
    return node.templateSpans.reduce((paths, span) => {
      const values = evaluate(span.expression, context);
      const filled = paths.flatMap((path) => join([path], path.endsWith('/') ? values.map((v) => v || PARAM) : values));
      return join([...new Set(filled)], [span.literal.text]);
    }, [node.head.text]);
  }
  if (ts.isBinaryExpression(node)) {
    const left = evaluate(node.left, context);
    const right = evaluate(node.right, context);
    return node.operatorToken.kind === ts.SyntaxKind.PlusToken ? join(left, right) : [...new Set([...left, ...right])];
  }
  if (ts.isConditionalExpression(node)) {
    return [...new Set([...evaluate(node.whenTrue, context), ...evaluate(node.whenFalse, context)])];
  }
  if (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) || ts.isNonNullExpression(node)) {
    return evaluate(node.expression, context);
  }
  if (ts.isCallExpression(node)) return evaluateCall(node, context);
  if (ts.isIdentifier(node) || ts.isPropertyAccessExpression(node)) return evaluateName(node, context);
  return [PARAM];
}

// The path without its query, one PARAM for each segment known only at run time.
// PARAM glued to the end of a word is a query string built elsewhere.
export function normalise(path: string): string {
  const segments = path.split('?')[0].split('/').map((segment) => {
    if (!segment.includes(PARAM)) return segment;
    const word = segment.split(PARAM).join('');
    if (word === '') return PARAM;
    return segment.startsWith(word) ? word : PARAM;
  });
  return segments.join('/').replace(/(.)\/$/, '$1');
}

function isStudioClient(node: ts.Expression, checker: ts.TypeChecker): boolean {
  if (!ts.isIdentifier(node)) return false;
  const file = symbolOf(node, checker)?.valueDeclaration?.getSourceFile().fileName;
  return !!file?.endsWith('/src/api/client.ts');
}

function whereOf(node: ts.Node): string {
  const source = node.getSourceFile();
  const line = source.getLineAndCharacterOfPosition(node.getStart()).line + 1;
  return `${source.fileName.replace(/^.*\/src\//, 'src/')}:${line}`;
}

export function calledRoutes(files: string[], options: ts.CompilerOptions, host?: ts.CompilerHost): Call[] {
  const program = ts.createProgram(files, options, host);
  const checker = program.getTypeChecker();
  const sources = files.flatMap((file) => program.getSourceFile(file) ?? []);
  const context: Context = { checker, passed: passedArguments(sources, checker), bindings: new Map(), depth: 0 };
  const calls: Call[] = [];
  const walk = (node: ts.Node) => {
    ts.forEachChild(node, walk);
    if (!ts.isPropertyAccessExpression(node) || !isStudioClient(node.expression, checker)) return;
    const method = node.name.text;
    if (!METHODS.has(method) && method !== 'request') return;
    const call = node.parent;
    // api.request, or api.post handed on as a value, cannot be read: it is reported, never skipped.
    if (method === 'request' || !ts.isCallExpression(call) || call.expression !== node) {
      calls.push({ method: method.toUpperCase(), path: PARAM, where: whereOf(node) });
      return;
    }
    for (const path of evaluate(call.arguments[0], context)) {
      calls.push({ method: method.toUpperCase(), path: normalise(path), where: whereOf(node) });
    }
  };
  sources.forEach(walk);
  return calls;
}
