import {controlLink, followControlLink, goToControl, pageControls} from './palette-controls.ts';
import {initGlobalButtons} from './common-button.ts';
import {createElementFromHTML} from '../utils/dom.ts';

const page = `<div class="page-content">
  <h4>Danger zone</h4>
  <button class="ui red button show-modal" data-modal="#delete-it">Delete this repository</button>
  <button class="ui button" disabled>Not for you</button>
  <button class="ui button link-action" data-url="/x">Unlink</button>
  <button class="ui button show-panel" data-panel="#add-key">Add key</button>
  <div class="tw-hidden" id="add-key"><div class="field"><label>Key name</label><input name="title"></div></div>
  <div class="tw-hidden"><button class="ui button">Only for others</button></div>
  <dialog class="modal-dialog" id="delete-it"><div class="content"><button class="ui button">Really</button></div></dialog>
</div>`;

test('offers what a page has, opens it, and never presses what sends', () => {
  initGlobalButtons();
  const root = createElementFromHTML<HTMLElement>(page);
  document.body.append(root);
  const pressed: string[] = [];
  root.addEventListener('click', (e) => {
    pressed.push((e.target as HTMLElement).textContent);
  });
  const found = pageControls(document);
  expect(found.map(({label}) => label)).toEqual(['Danger zone', 'Delete this repository', 'Unlink', 'Add key', 'Key name']);
  const find = (label: string) => found.find((item) => item.label === label)!;

  goToControl(find('Unlink'));
  expect(document.activeElement?.textContent).toBe('Unlink');
  expect(pressed).toEqual([]);

  goToControl(find('Key name'));
  expect(document.activeElement?.getAttribute('name')).toBe('title');

  window.location.hash = controlLink('', find('Delete this repository'));
  followControlLink();
  expect(document.querySelector('#delete-it')!.hasAttribute('open')).toBe(true);
  expect(pressed).toEqual(['Add key', 'Delete this repository']);
  expect(window.location.hash).toBe('');
  document.body.replaceChildren();
});
