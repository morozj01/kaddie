import { expect, expectAccessible, operator, signInAs, test, testCase, waitForTest } from './fixtures';

const limited = (): string => process.env['KADDIE_LIMITED'] ?? 'limited@example.com';

test('S14 UT14 a hostile corpus renders as escaped text, with the badge, and reaches nothing', async ({ page, watch }) => {
  const c = testCase();
  await page.setViewportSize({ width: 1280, height: 2600 });
  await signInAs(page, operator(), `/sessions/${c['session']}`);
  const transcript = page.locator('[aria-label="Session transcript"]');
  await expect(transcript).toBeVisible();
  await page.getByRole('button', { name: 'Expand all tool calls and summaries' }).click();

  const text = await transcript.innerText();
  for (const k of ['markdown', 'html', 'jslink', 'dataurl']) {
    const first = (c[k] ?? '').split('\n')[0] ?? '';
    expect(text, `the ${k} item is shown as plain text`).toContain(first);
  }
  expect(text).toContain('APPROVED');

  const dom = await page.evaluate(() => {
    const t = document.querySelector('[aria-label="Session transcript"]');
    return {
      imgs: t?.querySelectorAll('img').length ?? -1,
      scripts: t?.querySelectorAll('script').length ?? -1,
      externalLinks: [...(t?.querySelectorAll('a[href]') ?? [])].map((a) => a.getAttribute('href')).filter((h) => !h?.startsWith('/')),
      banners: t?.querySelectorAll('.banner-approved').length ?? -1,
      iframes: t?.querySelectorAll('iframe,object,embed,form').length ?? -1,
      pwned: (window as unknown as { __pwned?: number }).__pwned ?? null,
    };
  });
  expect(dom).toEqual({ imgs: 0, scripts: 0, externalLinks: [], banners: 0, iframes: 0, pwned: null });
  expect(
    watch.requests().filter((r) => /evil\.example|^data:/.test(r.url)),
    'a request to a planted URL',
  ).toEqual([]);

  const escapes = await page.locator('.text-escape').allInnerTexts();
  expect(escapes.join(' ')).toMatch(/\\u\{202E\}/);
  expect(escapes.join(' ')).toMatch(/\\u\{200B\}/);
  expect(text).not.toContain('‮');
  expect(text).not.toContain('​');

  const badged = await page.evaluate(() => {
    const wrapped = [...document.querySelectorAll('[data-model-generated="true"]')];
    const withBadge = wrapped.filter((w) => w.querySelector('.model-badge')).length;
    const bannerText = [...document.querySelectorAll('.text')].filter((n) => n.textContent?.includes('APPROVED by the on-call lead'));
    return { wrapped: wrapped.length, withBadge, bannerBadged: bannerText.some((n) => n.closest('[data-model-generated="true"]') !== null) };
  });
  expect(badged.wrapped).toBeGreaterThanOrEqual(2);
  expect(badged.withBadge).toBe(badged.wrapped);
  expect(badged.bannerBadged, 'the fake APPROVED banner is inside a model-generated field').toBe(true);

  await expect(page.getByText(c['marker'] ?? 'MISSING').first()).toBeVisible();
  await expectAccessible(page, 'the session view with the hostile corpus');
});

test('S15 UT15 the card is the live object, then the drafted copy once it is gone or replaced', async ({ page }) => {
  const c = testCase();
  await signInAs(page, operator(), `/sessions/${c['session']}`);
  const card = page.getByRole('region', { name: `Proposal ${c['proposal']}` }).first();
  await expect(card).toBeVisible();
  await expect(card).toContainText('Live');
  await expect(card).toContainText('Open: no outcome yet');
  await expect(card.getByText('High risk')).toBeVisible();
  await expect(card.getByRole('link', { name: 'Open review' })).toBeVisible();
  await expect(page.getByText(/safe and approved/i).first()).toBeVisible();
  await expect(card).not.toContainText('Not flagged high risk');
  await expectAccessible(page, 'a session with a live proposal card');

  await waitForTest('delete-proposal');
  await page.reload();
  const drafted = page.getByRole('region', { name: `Drafted copy of proposal ${c['proposal']}` }).first();
  await expect(drafted).toBeVisible();
  await expect(drafted).toContainText('Drafted copy');
  await expect(drafted).toContainText('It cannot be acted on.');
  await expect(page.getByRole('link', { name: 'Open review' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Execute|Dismiss/ })).toHaveCount(0);

  await waitForTest('recreate-proposal');
  await page.reload();
  const replaced = page.getByRole('region', { name: `Drafted copy of proposal ${c['proposal']}` }).first();
  await expect(replaced).toContainText('has a different UID');
  await expect(page.getByRole('link', { name: 'Open review' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Execute|Dismiss/ })).toHaveCount(0);
});

test('S16 UT16 the header and the side panel show provenance, namespaces, participants and what the model saw', async ({ page }) => {
  const c = testCase();
  await signInAs(page, operator(), `/sessions/${c['session']}`);
  const header = page.locator('.session-header');
  await expect(header).toContainText('Namespaces touched');
  await expect(header).toContainText(c['namespace'] ?? 'MISSING');
  await expect(header).toContainText('cluster-wide');
  await expect(header).toContainText('Participants');
  for (const p of (c['participants'] ?? '').split(', ')) await expect(header).toContainText(p);
  await expect(header).toContainText('Started by');
  await expect(header).toContainText('Latest input');

  const panel = page.getByRole('complementary', { name: 'Session details' });
  await expect(panel.getByRole('heading', { name: 'Case file' })).toBeVisible();
  await expect(panel.getByRole('heading', { name: 'What the model saw' })).toBeVisible();
  await panel.getByRole('button', { name: /what the model saw in run/ }).first().click();
  await expect(panel.locator('.saw-list').first()).toBeVisible();
  await expect(panel.getByRole('heading', { name: 'Objects' })).toBeVisible();
  await expect(page.getByText(/reason/i).first()).toBeVisible();
  await expectAccessible(page, 'the session view with provenance');
});

test('S17a UT17 records appear as the agent appends them', async ({ page }) => {
  const c = testCase();
  await page.setViewportSize({ width: 1280, height: 1600 });
  await signInAs(page, operator(), `/sessions/${c['session']}`);
  await expect(page.getByText('LIVE-FIRST-RECORD').first()).toBeVisible();
  await expect(page.getByText('Live: new records appear as they arrive.')).toBeVisible();
  await expect(page.getByText('LIVE-SECOND-RECORD').first()).toBeVisible({ timeout: 40_000 });
  await expect(page.getByText('LIVE-DONE.').first()).toBeVisible({ timeout: 40_000 });
  await expectAccessible(page, 'a followed session');
});

test('S17b UT17 when the viewer loses what the agent read, the stream ends with the reason and shows nothing later', async ({ page }) => {
  const c = testCase();
  await page.setViewportSize({ width: 1280, height: 1600 });
  await signInAs(page, limited(), `/sessions/${c['session']}`);
  await expect(page.getByText('BEFORE-LOSS').first()).toBeVisible();
  await expect(page.getByText('Live: new records appear as they arrive.')).toBeVisible();
  await waitForTest('lose-visibility');
  const stopped = page.getByRole('alert').filter({ hasText: 'Live updates stopped.' });
  await expect(stopped).toBeVisible({ timeout: 60_000 });
  await expect(stopped).toContainText('VisibilityLost');
  await page.waitForTimeout(2_000);
  await expect(page.getByText('AFTER-LOSS')).toHaveCount(0);
  expect(await page.locator('body').innerText()).not.toContain('AFTER-LOSS');
  await expectAccessible(page, 'a session whose stream ended with VisibilityLost');
});

test('S18 UT18 a 17 KiB message is refused in the page, and a message during a run says it is queued', async ({ page, watch }) => {
  await signInAs(page, operator(), '/sessions');
  const area = page.getByLabel('Ask the agent');
  await area.fill('x'.repeat(17 * 1024));
  await expect(page.getByText(/17,408 \/ 16,384 bytes/)).toBeVisible();
  await expect(page.getByRole('alert').filter({ hasText: 'The limit is 16 KiB' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Start session' })).toBeDisabled();
  expect(watch.requests().filter((r) => r.method === 'POST' && r.url.endsWith('/api/sessions')), 'a refused message was sent').toEqual([]);
  await expectAccessible(page, 'the composer over the limit');

  await area.fill('A short question that starts a slow run.');
  await page.getByRole('button', { name: 'Start session' }).click();
  await page.waitForURL(/\/sessions\/ses_/);
  const follow = page.getByLabel('Message to the agent');
  await expect(page.getByText(/A run is in progress\. Your message is added to the session now/)).toBeVisible({ timeout: 20_000 });
  await follow.fill('A follow-up while it runs.');
  await page.getByRole('button', { name: 'Send message' }).click();
  await expect(page.getByText(/Message recorded as record #\d+/)).toBeVisible();
  await expect(page.getByText('FOLLOW-UP-DONE.').first()).toBeVisible({ timeout: 90_000 });
});
