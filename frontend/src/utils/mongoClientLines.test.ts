import { describe, expect, test } from 'vitest';
import { mongoClientLines } from './mongoClientLines';
import { mongoAddress } from '../api/mongoUsers';

describe('the lines a person copies to connect (EXC-1387)', () => {
  const uri = mongoAddress('app:<password>', 'db.example.test', 30101, true, 'p1-ca.crt');

  test('the address names the certificate file', () => {
    expect(uri).toBe('mongodb://app:<password>@db.example.test:30101/?tls=true&authMechanism=SCRAM-SHA-256&directConnection=true&retryWrites=false&tlsCAFile=p1-ca.crt');
  });

  test('with no certificate it names no file', () => {
    expect(mongoAddress('app:<password>', 'h', 1, true)).not.toContain('tlsCAFile');
  });

  test('mongosh, Node.js and Python each take the same address, quoted', () => {
    expect(mongoClientLines(uri)).toEqual([
      { name: 'mongosh', code: `mongosh "${uri}"` },
      { name: 'Node.js', code: `import { MongoClient } from 'mongodb';\nconst client = await new MongoClient("${uri}").connect();`, file: '.mjs' },
      { name: 'Python', code: `from pymongo import MongoClient\nclient = MongoClient("${uri}")` },
    ]);
  });
});
