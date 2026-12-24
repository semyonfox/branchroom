import {groupPaletteResults} from './command-palette.ts';
import {searchPalette} from './palette-search.ts';
import type {PaletteResult} from './command-palette.ts';

const labels = (names: string[], query: string) => searchPalette(names.map((label) => ({label})), query);

test('ranks exact names before prefixes and paths, and keeps the order without a query', () => {
  const files = ['src/tides.go', 'Tides guide', 'tides', 'other.go', 'Tides calendar'];
  const found = (query: string) => labels(files, query).matches.map(({item}) => item.label);
  expect(found(' TIDES ')).toEqual(['tides', 'Tides guide', 'Tides calendar', 'src/tides.go']);
  expect(found('tides guide')[0]).toBe('Tides guide');
  expect(found('')).toEqual(files);
  expect(labels(['Merge without waiting for the rules', 'Select merge style'], 'merge').matches[0].item.label).toBe('Select merge style');
});

test('finds other words, typos and split words, and offers the closest when nothing fits', () => {
  const pages = ['README.md', 'Pull requests', 'Collaborators', 'Sign in fails on Safari', 'Appearance', 'v12 release'];
  const first = (query: string) => labels(pages, query).matches[0]?.item.label;
  expect(['read me', 'merge request', 'colaborators', 'how do I change the theme', 'login broken'].map(first)).toEqual(['README.md', 'Pull requests', 'Collaborators', 'Appearance', 'Sign in fails on Safari']);
  expect(first('v13')).toBeUndefined();
  expect(labels(['Round to tenths', 'Code'], 'rouding').matches[0].item.label).toBe('Round to tenths');
  expect(labels(['dara/pace-board'], 'dark').matches).toEqual([]); // a real word isn't a typo of another
  const unsure = labels(pages, 'safari battery drain overnight');
  expect(unsure.matches).toEqual([]);
  expect(unsure.closest[0].item.label).toBe('Sign in fails on Safari');
  expect(labels(pages, 'xyzzy')).toEqual({matches: [], closest: []});
});

test('the section with the best match comes first', () => {
  const items: PaletteResult[] = [{section: 'files', label: 'docs/theme-notes/old.md'}, {section: 'commands', label: 'Appearance', keywords: 'theme'}];
  expect(groupPaletteResults(items, 'appearance').groups.map(([section]) => section)).toEqual(['commands', 'files']);
  expect(groupPaletteResults(items, '').groups.map(([section]) => section)).toEqual(['files', 'commands']);
});
