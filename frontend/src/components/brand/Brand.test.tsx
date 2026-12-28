import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { readFileSync, readdirSync } from 'node:fs';
import { join, relative } from 'node:path';
import { AuthLayoutV2 } from '../layout/v2/AuthLayoutV2';
import { TopBar } from '../layout/v2/TopBar';
import { AdminShell } from '../layout/v2/AdminShell';

vi.mock('../../api/client', () => ({ api: { get: vi.fn().mockResolvedValue({ data: {} }), post: vi.fn() } }));

const SRC = join(process.cwd(), 'src');
const ICON = '/logo-icon-96.png';

// Drawings that are not our mark: two charts, the service map's lines, the diagram arrowheads and the envelope on "check your mail".
const OTHER_DRAWINGS = [
  'components/admin/analytics/BarChart.tsx',
  'components/schema/MarkerDefinitions.tsx',
  'components/services/v2/MetricChart.tsx',
  'components/services/v2/ServicesCanvas.tsx',
  'pages/RegisterPage.tsx',
];

const sources = readdirSync(SRC, { recursive: true, encoding: 'utf8' })
  .filter((file) => file.endsWith('.tsx') && !file.endsWith('.test.tsx'))
  .map((file) => ({ file: relative(SRC, join(SRC, file)), text: readFileSync(join(SRC, file), 'utf8') }));

const filesWith = (pattern: RegExp) => sources.filter(({ text }) => pattern.test(text)).map(({ file }) => file).sort();

function show(ui: React.ReactNode) {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  );
}

function expectOurMark(container: HTMLElement, name: string) {
  const image = container.querySelector(`img[src="${ICON}"]`);
  expect(image).not.toBeNull();
  // Decorative: the name is text beside it, so it is still read and seen when the picture does not load.
  expect(image).toHaveAttribute('alt', '');
  expect(image).toHaveAttribute('width', '24');
  expect(image).toHaveAttribute('height', '24');
  expect(image?.nextElementSibling).toHaveTextContent(name);
}

describe('our name always comes with our icon', () => {
  test('the sign-in frame shows the picture beside the name', () => {
    const { container } = show(<AuthLayoutV2><p>form</p></AuthLayoutV2>);
    expectOurMark(container, 'Excalibase');
    expect(screen.getByText('form')).toBeInTheDocument();
  });

  test('the top bar shows the same picture', () => {
    const { container } = show(<TopBar />);
    expectOurMark(container, 'Excalibase');
  });

  test('the admin console header shows it too', () => {
    const { container } = show(<AdminShell />);
    expectOurMark(container, 'Excalibase Admin');
  });

  test('no page draws a mark of its own', () => {
    expect(filesWith(/<svg[\s>]/)).toEqual(OTHER_DRAWINGS);
    expect(filesWith(/logo[\w-]*\.(png|svg|jpe?g|webp|ico)/)).toEqual(['components/brand/Brand.tsx']);
    expect(filesWith(/>\s*Excalibase( Admin)?\s*</)).toEqual([]);
  });

  test('the picture is a real 96 by 96 PNG, far smaller than the big one, which stays', () => {
    const small = readFileSync(join(process.cwd(), 'public', ICON));
    expect(small.subarray(1, 4).toString()).toBe('PNG');
    expect([small.readUInt32BE(16), small.readUInt32BE(20)]).toEqual([96, 96]);
    expect(small.length).toBeLessThan(20_000);
    expect(readFileSync(join(process.cwd(), 'public', 'logo-icon.png')).length).toBeGreaterThan(200_000);
  });
});
