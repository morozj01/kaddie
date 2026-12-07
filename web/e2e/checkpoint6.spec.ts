import { expect, expectAccessible, operator, signInAs, test, testCase } from './fixtures';

test('Checkpoint 6 Flow A: sign in, ask, the agent proposes, preview, execute as me, see the outcome', async ({ page, watch }) => {
  const c = testCase();
  await signInAs(page, operator(), '/sessions');
  await expect(page.getByRole('heading', { name: 'Start a session' })).toBeVisible();
  await expectAccessible(page, 'the session list');

  await page.getByLabel('Ask the agent').fill(c['question'] ?? 'MISSING');
  await page.getByRole('button', { name: 'Start session' }).click();
  await page.waitForURL(/\/sessions\/ses_/);

  await expect(page.getByText(c['answer'] ?? 'MISSING').first()).toBeVisible({ timeout: 4 * 60_000 });
  const card = page.getByRole('region', { name: /^Proposal / }).first();
  await expect(card).toBeVisible();
  await expect(card).toContainText('Live');
  await expect(card).toContainText('Open: no outcome yet');
  const name = (await card.getByRole('link', { name: 'Open review' }).getAttribute('href'))?.split('/').pop() ?? '';
  expect(name).not.toBe('');
  await expectAccessible(page, 'the session with the agent’s proposal');

  await card.getByRole('link', { name: 'Open review' }).click();
  await expect(page.getByRole('heading', { name: new RegExp(`Proposal ${name}`) })).toBeVisible();
  await expect(page.getByText(/Preview returned for resource version/)).toBeVisible();
  await expect(page.getByRole('region', { name: 'Origin' })).toContainText('Justification');
  await expect(page.getByRole('region', { name: 'Requests' })).toContainText('replicas');
  await expectAccessible(page, 'the proposal review view');
  expect(watch.requests().filter((r) => r.method === 'POST' && r.url.endsWith('/execute'))).toEqual([]);

  await page.getByRole('button', { name: 'Execute' }).click();
  await expect(page.getByRole('heading', { name: 'Execution result: Executed' })).toBeVisible();
  await expect(page.getByRole('region', { name: 'Execution result' }).getByText('Succeeded')).toHaveCount(1);
  await expectAccessible(page, 'the execution result');
  await page.reload();
  await expect(page.getByText(/already has an outcome \(Executed by oidc:/)).toBeVisible();
});
