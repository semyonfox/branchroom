import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import {apiCreateFiles, apiCreateRepo, randomString} from './utils.ts';

test('repo readme', async ({page}) => {
  const repoName = `e2e-readme-${randomString(8)}`;
  const owner = env.GITEA_TEST_E2E_USER;
  await apiCreateRepo(page.request, {name: repoName, autoInit: false});
  await apiCreateFiles(page.request, owner, repoName, [
    {path: 'README.md', content: `# ${repoName}\n\n[File guide](#files)\n\n${'More information.\n\n'.repeat(35)}## Files\n\nCheck your version.`},
  ]);
  const url = `/${owner}/${repoName}`;
  await page.goto(url);
  await expect(page.locator('#readme')).toContainText(repoName);
  const heading = page.getByRole('heading', {name: 'Files', exact: true});
  // compares raw edges because webkit rounds the clip and reports a ratio just under 1 for a fully visible heading
  const expectFullyVisible = () => expect.poll(() => heading.evaluate((el) => {
    const rect = el.getBoundingClientRect();
    const areas = [new DOMRect(0, 0, window.innerWidth, window.innerHeight)];
    for (let parent = el.parentElement!; parent !== document.body; parent = parent.parentElement!) {
      if (getComputedStyle(parent).overflow !== 'visible') areas.push(parent.getBoundingClientRect());
    }
    return areas.every((area) => rect.top >= area.top && rect.right <= area.right && rect.bottom <= area.bottom && rect.left >= area.left);
  })).toBe(true);
  await expect(heading).not.toBeInViewport();
  await page.getByRole('link', {name: 'File guide'}).click();
  await expectFullyVisible();
  await page.goto(`${url}?from=guide#files`);
  await expectFullyVisible();
  await page.getByRole('link', {name: 'Browse repository files'}).click();
  await expect(page.locator('#repo-files-table')).toBeInViewport();
});
