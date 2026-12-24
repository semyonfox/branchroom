import {env} from 'node:process';
import {expect, test} from '@playwright/test';
import {apiCreateRepo, login, randomString} from './utils.ts';

test('the command palette reaches every setting and opens the dialog itself', async ({page, request}) => {
  const link = `/${env.GITEA_TEST_E2E_USER}/e2e-palette-${randomString(8)}`;
  await Promise.all([apiCreateRepo(request, {name: link.split('/')[2]}), login(page)]);
  const input = page.locator('#forge-palette-input');
  for (const url of [`${link}/settings`, `${link}/settings/branches/edit`, '/user/settings/appearance']) {
    await page.goto(url);
    // what a screen reader finds on the page, so a new row that the palette can't name fails here
    const snapshot = await page.locator('.page-content').ariaSnapshot();
    const names = Array.from(snapshot.matchAll(/- (?:button|checkbox|radio|textbox|spinbutton) "((?:[^"\\]|\\.)+)"/g), ([, name]) => (JSON.parse(`"${name}"`) as string).replace(/ \*$/, '').slice(0, 60));
    expect(names.length).toBeGreaterThan(0);
    await page.keyboard.press('Control+k');
    await expect(input).toBeFocused();
    const missing = await input.evaluate((el: HTMLInputElement, wanted) => wanted.filter((name) => {
      el.value = name;
      el.dispatchEvent(new Event('input'));
      return Array.from(document.querySelectorAll('.forge-palette-option:not(.forge-palette-wider)'), (option) => option.textContent).every((label) => !label.includes(name));
    }), names);
    expect(missing, url).toEqual([]);
  }

  await page.goto(link);
  await page.keyboard.press('Control+k');
  await input.fill('delete this repository');
  await expect(page.getByRole('option', {name: 'Delete This Repository'}).first()).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('Enter');
  await expect(page.getByRole('dialog', {name: 'Delete This Repository'})).toBeVisible();
  await expect(page).toHaveURL(`${link}/settings`);
});
