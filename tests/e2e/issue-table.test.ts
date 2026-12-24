import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import {login, apiCreateRepo, apiCreateIssue, apiHeaders, baseUrl, randomString} from './utils.ts';

test('edit the issue table with the keyboard and keep a concurrent change', async ({page}) => {
  const owner = env.GITEA_TEST_E2E_USER;
  const repo = `e2e-table-${randomString(8)}`;
  await Promise.all([login(page), apiCreateRepo(page.request, {name: repo})]);
  const api = `${baseUrl()}/api/v1/repos/${owner}/${repo}`;
  const fieldResp = await page.request.post(`${api}/issue_fields`, {headers: apiHeaders(), data: {name: 'Stage', kind: 'select', options: ['todo', 'doing', 'done']}});
  expect(fieldResp.ok()).toBeTruthy();
  const field: {id: number} = await fieldResp.json();
  const {index} = await apiCreateIssue(page.request, {owner, repo, title: 'Table issue'});

  await page.goto(`/${owner}/${repo}/issues?layout=table&columns=title,field.${field.id}`);
  const stage = page.locator('td[data-label="Stage"]').first();
  await page.getByRole('gridcell').filter({hasText: 'Table issue'}).focus();
  await page.keyboard.press('ArrowRight');
  await expect(stage).toBeFocused();
  await page.keyboard.press('Enter');
  const editor = stage.getByRole('combobox', {name: 'Stage'});
  await expect(editor).toBeFocused();
  await editor.selectOption('doing');
  await page.keyboard.press('Enter');
  await expect(stage).toHaveText('doing');
  await expect(stage).toBeFocused();

  // someone else changes the value, so the stale edit is refused and shows theirs
  const other = await page.request.patch(`${api}/issues/${index}/fields`, {headers: apiHeaders(), data: {fields: [{field: 'Stage', value: 'done'}]}});
  expect(other.ok()).toBeTruthy();
  await page.keyboard.press('Enter');
  await editor.selectOption('todo');
  await page.keyboard.press('Enter');
  await expect(stage.getByRole('alert')).toBeVisible();
  await expect(stage).toContainText('done');
});
