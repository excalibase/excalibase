// What a person copies to connect with each client. All three read tlsCAFile from the address itself. The
// address is put in double quotes: its user and password are percent-encoded, so it holds none.
export function mongoClientLines(uri: string): ReadonlyArray<{ readonly name: string; readonly code: string; readonly file?: string }> {
  return [
    { name: 'mongosh', code: `mongosh "${uri}"` },
    { name: 'Node.js', code: `import { MongoClient } from 'mongodb';\nconst client = await new MongoClient("${uri}").connect();`, file: '.mjs' },
    { name: 'Python', code: `from pymongo import MongoClient\nclient = MongoClient("${uri}")` },
  ];
}
