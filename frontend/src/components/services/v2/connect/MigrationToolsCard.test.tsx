import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MigrationToolsCard } from './MigrationToolsCard';
import type { ProjectEndpoint } from '../../../../api/projectEndpoint';

const tools = {
  env: 'DATABASE_URL="a/shop"\nSHADOW_DATABASE_URL="a/shop_shadow"\n', prismaConfig: 'PRISMA', drizzleConfig: 'DRIZZLE',
  warnings: ['Prisma empties the database.', 'All data will be lost'], baseline: 'npx prisma db pull', needsCa: false,
};
const endpoint = (migrationTools?: typeof tools) => ({ projectId: 'p1', caCertificate: 'PEM', migrationTools }) as unknown as ProjectEndpoint;

describe('Prisma and Drizzle card', () => {
  test('shows the lines, the configs, the warnings and the baseline as sent', () => {
    render(<MigrationToolsCard endpoint={endpoint(tools)} />);
    for (const text of ['SHADOW_DATABASE_URL="a/shop_shadow"', 'PRISMA', 'DRIZZLE', 'All data will be lost', 'npx prisma db pull']) {
      expect(screen.getByRole('region', { name: 'Prisma and Drizzle' })).toHaveTextContent(text);
    }
  });

  test('does not say a second time what the control plane already says', () => {
    render(<MigrationToolsCard endpoint={endpoint(tools)} />);
    expect(screen.queryByText(/Put your password/)).not.toBeInTheDocument();
  });

  test('Copy puts the .env lines on the clipboard unchanged', async () => {
    const user = userEvent.setup();
    const write = vi.spyOn(navigator.clipboard, 'writeText');
    render(<MigrationToolsCard endpoint={endpoint(tools)} />);
    await user.click(screen.getByRole('button', { name: 'Copy .env lines' }));
    expect(write).toHaveBeenCalledWith(tools.env);
  });

  test('offers the certificate when the addresses name it', () => {
    render(<MigrationToolsCard endpoint={endpoint({ ...tools, needsCa: true })} />);
    expect(screen.getByText(/beside your project files/)).toBeInTheDocument();
  });

  test('is not there while the control plane sends no lines', () => {
    const { container } = render(<MigrationToolsCard endpoint={endpoint()} />);
    expect(container).toBeEmptyDOMElement();
    expect(render(<MigrationToolsCard />).container).toBeEmptyDOMElement();
  });
});
