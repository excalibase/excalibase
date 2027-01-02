import { expect, test } from 'vitest';

// Access can be given for one project, so a role's name says too little there (EXC-1562). A page of a project asks
// useProjectRole, useProjectGate or RoleGate; only the files below may read the name of a role, each for its reason.
const MAY: Record<string, string> = {
  '../hooks/useProjectRole.ts': 'the one home: the role, and the server\'s answer for this project',
  '../api/keyPolicies.ts': 'policies of an org, not of a project',
  '../pages/home/HomePage.tsx': 'the org\'s own page; cancelling a deletion is the Owner\'s, and its project answers 409',
  '../pages/org/MemberRow.tsx': 'the members of an org', '../pages/org/MemberTable.tsx': 'the members of an org',
  '../pages/org/UsersConfirms.tsx': 'the members of an org', '../pages/org/ownerLoss.ts': 'the members of an org',
  '../pages/org/useOwnerQuestion.ts': 'the members of an org', '../pages/org/OrgList.tsx': 'the list of orgs',
};
const NAME = `['"](?:owner|admin|developer|viewer)['"]`;
const READS = [
  new RegExp(`[rR]ole\\b[^\\n;]{0,20}[!=]==?\\s*${NAME}`),
  new RegExp(`${NAME}\\s*[!=]==?\\s*[\\w.?]*[rR]ole\\b`),
  new RegExp(`\\[[^\\]\\n]*${NAME}[^\\]\\n]*\\]\\)?\\.(?:includes|has)\\(`),
  new RegExp(`new Set\\(\\[[^\\]]*${NAME}[^\\]]*${NAME}`),
  /\bholds\([^,\n]*[rR]ole\b/,
  /case '(?:owner|developer|viewer)'/,
];

const readsAName = (text: string) => READS.some((read) => read.test(text));
const sources = import.meta.glob<string>(['../**/*.ts', '../**/*.tsx', '!../**/*.test.*', '!../test/**', '!../**/*[kK]it.ts*'], { query: '?raw', import: 'default', eager: true });

test('no page of a project asks for the name of a role', () => {
  // import.meta.glob names a file of this folder ./x
  const found = Object.entries(sources).filter(([, text]) => readsAName(text)).map(([path]) => path.replace(/^\.\//, '../hooks/'));
  expect(found.filter((path) => !(path in MAY) && path !== '../hooks/useProjectGate.ts')).toEqual([]);
});

test.each(["role === 'viewer'", "const A = new Set(['owner', 'admin']);", "['owner', 'admin'].includes(role)", "holds(org?.role ?? null, 'developer')", "if (org.role !== 'admin')"])('the guard sees %s', (line) => {
  expect(readsAName(line)).toBe(true);
});
