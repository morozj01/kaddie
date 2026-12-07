// @vitest-environment node
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

import { findProblems } from './check-csp.mjs';

const clean = '<!doctype html><html><head><link rel="stylesheet" href="/assets/a.css"></head><body><div id="root"></div><script type="module" src="/assets/a.js"></script></body></html>';

function dist(files) {
  const dir = mkdtempSync(join(tmpdir(), 'csp-'));
  mkdirSync(join(dir, 'assets'));
  for (const [name, body] of Object.entries({ 'index.html': clean, ...files })) writeFileSync(join(dir, name), body);
  return dir;
}

describe('check-csp', () => {
  it('passes a clean build, including SVG namespace strings in JS', () => {
    const dir = dist({ 'assets/a.js': 'const ns="http://www.w3.org/2000/svg";', 'assets/a.css': 'a{color:red}' });
    expect(findProblems(dir)).toEqual([]);
  });

  it.each([
    ['inline script', 'index.html', '<html><body><script>alert(1)</script></body></html>', 'inline <script>'],
    ['inline handler', 'index.html', '<html><body><div onclick="x()"></div></body></html>', 'event handler'],
    ['style attribute', 'index.html', '<html><body><div style="color:red"></div></body></html>', 'style attribute'],
    ['style block', 'index.html', '<html><head><style>a{}</style></head></html>', '<style>'],
    ['external script', 'index.html', '<html><body><script src="https://cdn.example.com/x.js"></script></body></html>', 'non-self origin'],
    ['protocol-relative link', 'index.html', '<html><head><link rel="stylesheet" href="//fonts.example.com/x.css"></head></html>', 'non-self origin'],
    ['css import', 'assets/a.css', '@import url("https://fonts.example.com/x.css");', 'non-self origin'],
    ['css url', 'assets/a.css', 'a{background:url(https://img.example.com/x.png)}', 'non-self origin'],
    ['js fetch', 'assets/a.js', 'fetch("https://telemetry.example.com/e")', 'non-self origin'],
    ['js dynamic import', 'assets/a.js', 'import("https://cdn.example.com/m.js")', 'non-self origin'],
  ])('fails on %s', (_name, file, body, want) => {
    const problems = findProblems(dist({ [file]: body }));
    expect(problems.join('\n')).toContain(want);
  });

  it('fails when there is no index.html', () => {
    const dir = mkdtempSync(join(tmpdir(), 'csp-'));
    expect(findProblems(dir).join('\n')).toContain('no index.html');
  });
});
