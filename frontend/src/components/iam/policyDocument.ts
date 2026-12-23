import type { PolicyDocument } from '../../api/iam';
import type { ProjectContainer } from '../../api/projectContainers';
import type { Parsed } from '../policyEditor/VisualJsonEditor';
import { duplicateKey, duplicateKeyProblem } from '../policyEditor/duplicateKey';

const DOCUMENT_FIELDS = ['version', 'statements'];
const STATEMENT_FIELDS = ['effect', 'actions', 'resources'];

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);
const isTextList = (value: unknown): boolean => Array.isArray(value) && value.every((item) => typeof item === 'string');
const unknownField = (value: Record<string, unknown>, known: readonly string[]) => Object.keys(value).find((key) => !known.includes(key));

function statementProblem(statement: unknown, index: number): string | null {
  const where = `statement ${index + 1}`;
  if (!isObject(statement)) return `${where} is not an object`;
  const extra = unknownField(statement, STATEMENT_FIELDS);
  if (extra) return `${where} has a field the Visual tab cannot show: "${extra}"`;
  if (statement.effect !== 'allow' && statement.effect !== 'deny') return `${where}: "effect" must be "allow" or "deny"`;
  if (!isTextList(statement.actions)) return `${where}: "actions" must be a list of text`;
  if (!isTextList(statement.resources)) return `${where}: "resources" must be a list of text`;
  return null;
}

function documentProblem(document: unknown): string | null {
  if (!isObject(document)) return 'The document must be an object';
  const extra = unknownField(document, DOCUMENT_FIELDS);
  if (extra) return `The document has a field the Visual tab cannot show: "${extra}"`;
  if (typeof document.version !== 'number') return 'The document needs a "version" number';
  if (!Array.isArray(document.statements)) return '"statements" must be a list';
  return document.statements.map((statement, index) => statementProblem(statement, index)).find((problem) => problem !== null) ?? null;
}

// Only the shape is judged here, so that switching tabs loses nothing. What a document may say is the server's rule.
export function parsePolicyText(text: string): Parsed<PolicyDocument> {
  let document: unknown;
  try {
    document = JSON.parse(text);
  } catch (err) {
    return { ok: false, error: `The document is not valid JSON: ${(err as Error).message}` };
  }
  const twice = duplicateKey(text);
  const problem = twice === null ? documentProblem(document) : duplicateKeyProblem(twice);
  return problem ? { ok: false, error: problem } : { ok: true, value: document as PolicyDocument };
}

export interface ResourceOption {
  readonly value: string;
  readonly label: string;
}

function containerOptions(container: ProjectContainer): ResourceOption[] {
  const project = `project/${container.id}`;
  const databases = container.services.filter((service) => service.kind === 'database');
  const own = databases.flatMap((database) => [
    { value: `${project}/database/${database.id}`, label: `${container.name}: database ${database.name}` },
    { value: `${project}/database/${database.id}/*`, label: `${container.name}: everything in database ${database.name}` },
  ]);
  // An app or site is named under its database; with several the list does not say which, so those are typed.
  const running = databases.length === 1
    ? container.services.filter((service) => service.kind !== 'database').map((service) => ({
      value: `${project}/database/${databases[0].id}/${service.kind}/${service.id}`, label: `${container.name}: ${service.kind} ${service.name}`,
    }))
    : [];
  return [
    { value: project, label: `${container.name}: the project` },
    { value: `${project}/*`, label: `${container.name}: everything in it` },
    ...own, ...running,
  ];
}

export const resourceOptions = (containers: readonly ProjectContainer[]): ResourceOption[] =>
  [{ value: '*', label: 'All resources' }, ...containers.flatMap(containerOptions)];
