import {initInboxQueue} from './inbox-queue.ts';
import {POST} from '../modules/fetch.ts';
import {showErrorToast} from '../modules/toast.ts';

vi.mock('../modules/fetch.ts', () => ({POST: vi.fn()}));
vi.mock('../modules/toast.ts', () => ({showErrorToast: vi.fn()}));

test('a failed request unlocks the bar and says why', async () => {
  document.body.innerHTML = `<div class="forge-queue-bar" data-queue-next="/inbox?next=1" data-failed="Couldn't save">
    <button class="forge-queue-skip" type="button">Skip</button>
    <form class="forge-queue-form" action="/review" data-did="approve">
      <button type="submit" data-busy="Saving"><span>Approve</span></button>
    </form>
    <dialog>
      <form class="forge-queue-form forge-queue-merge-form" action="/merge">
        <input type="checkbox" name="delete_branch_after_merge" value="true" checked>
        <button type="submit">Merge</button>
      </form>
    </dialog>
  </div>`;
  initInboxQueue();
  const button = document.querySelector<HTMLButtonElement>('button[type="submit"]')!;

  vi.mocked(POST).mockRejectedValueOnce(new TypeError('Failed to fetch'));
  button.click();
  await vi.waitFor(() => expect(showErrorToast).toHaveBeenCalledWith("Couldn't save"));
  expect(button.disabled).toBe(false);
  expect(button.textContent).toBe('Approve');
  expect(document.body.classList.contains('forge-queue-leaving')).toBe(false);

  vi.mocked(POST).mockResolvedValueOnce(Response.json({errorMessage: 'Branch is out of date'}, {status: 409}));
  document.querySelector<HTMLInputElement>('input[type=checkbox]')!.click();
  const merge = document.querySelector<HTMLButtonElement>('dialog button')!;
  merge.click();
  await vi.waitFor(() => expect(showErrorToast).toHaveBeenCalledWith('Branch is out of date'));
  expect(merge.disabled).toBe(false);
  const data = vi.mocked(POST).mock.lastCall![1]!.data;
  expect(data instanceof FormData && data.get('delete_branch_after_merge')).toBe('false');
});
