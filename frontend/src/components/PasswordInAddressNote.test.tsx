import { describe, expect, test } from 'vitest';
import { render, screen } from '@testing-library/react';
import { PASSWORD_IN_ADDRESS, PASSWORD_PLACEHOLDER, StringRow } from './ConnectionParts';

describe('an address that takes a password', () => {
  test('says how to write one with special characters', () => {
    render(<StringRow testId="conn-x" label="Public" value={`postgresql://app:${PASSWORD_PLACEHOLDER}@h:1/db`} />);
    expect(screen.getByText(PASSWORD_IN_ADDRESS)).toBeInTheDocument();
    for (const code of ['%25', '%2F', '%23', '%3F', '%40', '%3A', '%20']) expect(PASSWORD_IN_ADDRESS).toContain(code);
  });

  test('says nothing under a string that takes none', () => {
    render(<StringRow testId="conn-x" label="JDBC" value="jdbc:mysql://h:1/db" />);
    expect(screen.queryByText(PASSWORD_IN_ADDRESS)).not.toBeInTheDocument();
  });
});
