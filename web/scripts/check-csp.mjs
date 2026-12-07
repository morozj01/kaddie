import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const EXTERNAL = String.raw`(?:https?:|wss?:)?//`;

function walk(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? walk(join(dir, e.name)) : [join(dir, e.name)],
  );
}

function htmlProblems(text) {
  const out = [];
  for (const m of text.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)) {
    if (m[2].trim() !== '') out.push('inline <script> body');
  }
  if (/<style\b/i.test(text)) out.push('inline <style> block');
  if (/<[a-z][^>]*\son[a-z]+\s*=/i.test(text)) out.push('inline event handler attribute');
  if (/<[a-z][^>]*\sstyle\s*=/i.test(text)) out.push('style attribute');
  if (new RegExp(String.raw`<[a-z][^>]*\s(?:src|href|action|poster|data)\s*=\s*["']?\s*${EXTERNAL}`, 'i').test(text)) {
    out.push('reference to a non-self origin');
  }
  return out;
}

function cssProblems(text) {
  return new RegExp(String.raw`(?:url\(\s*|@import\s+(?:url\(\s*)?)["']?\s*${EXTERNAL}`, 'i').test(text)
    ? ['reference to a non-self origin']
    : [];
}

// JS legitimately contains strings such as the SVG namespace URL, so only
// loading calls and imports are matched, not every URL.
function jsProblems(text) {
  const call = String.raw`\b(?:import|fetch|importScripts|EventSource|WebSocket)\s*\(\s*["'\x60]\s*${EXTERNAL}`;
  const from = String.raw`\b(?:from|import)\s*["']\s*${EXTERNAL}`;
  return new RegExp(`${call}|${from}`).test(text) ? ['reference to a non-self origin'] : [];
}

export function findProblems(dir) {
  const checks = { '.html': htmlProblems, '.css': cssProblems, '.js': jsProblems, '.mjs': jsProblems };
  const out = [];
  for (const file of walk(dir)) {
    const check = checks[file.slice(file.lastIndexOf('.'))];
    if (!check) continue;
    for (const p of check(readFileSync(file, 'utf8'))) out.push(`${file}: ${p}`);
  }
  if (!walk(dir).some((f) => f.endsWith('index.html'))) out.push(`${dir}: no index.html (run npm run build)`);
  return out;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const problems = findProblems(process.argv[2] ?? 'dist');
  if (problems.length > 0) {
    console.error(`CSP check failed:\n${problems.map((p) => `  ${p}`).join('\n')}`);
    process.exit(1);
  }
  console.log('CSP check passed');
}
